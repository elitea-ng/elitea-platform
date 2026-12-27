package assistantgrant

// The panel and its turns (migration 0450).
//
// A panel is opened once, after the sign-in check, and every grant of it ends
// at most fifteen minutes after that moment, however often a turn is claimed
// again. A turn that is claimed again (a new generation of its execution) does
// not make a second live grant: IssueForExecution replaces the credential of
// the one row, and the replaced credential is refused at its next call. A
// closed panel, a revoked grant or an ended session issue nothing.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrPanelClosed is an issue for a panel that was closed, ended or ran out of
// its fifteen minutes. Like ErrInvalid it tells a caller nothing more.
var ErrPanelClosed = errors.New("assistantgrant: the panel is closed")

// ErrNoTurn is an issue for an execution that no turn of a panel names.
var ErrNoTurn = errors.New("assistantgrant: no turn of a panel runs in this execution")

// Panel is one open panel.
type Panel struct {
	ID         string
	Person     objectids.UserID
	SessionRef int64
	OpenedAt   time.Time
}

// Deadline is the end of every grant of the panel.
func (p Panel) Deadline() time.Time { return p.OpenedAt.Add(MaxLifetime) }

// OpenPanel records a panel opened by a person on a browser session. The
// caller has already passed the sign-in check; the time of the database is the
// moment the fifteen minutes count from.
func OpenPanel(ctx context.Context, q Querier, person objectids.UserID, sessionRef int64) (Panel, error) {
	if !person.Valid() || sessionRef <= 0 {
		return Panel{}, errors.New("assistantgrant: a panel names a person and a browser session")
	}
	p := Panel{ID: uuid.NewString(), Person: person, SessionRef: sessionRef}
	err := q.QueryRow(ctx, `
		INSERT INTO elitea_auth.admin_assistant_panels (id, person_id, browser_session_ref, opened_at)
		VALUES ($1::uuid, $2, $3, now()) RETURNING opened_at`, p.ID, person, sessionRef).Scan(&p.OpenedAt)
	if err != nil {
		return Panel{}, fmt.Errorf("assistantgrant: open panel: %w", err)
	}
	return p, nil
}

// AddTurn records a turn of an open panel before its execution exists. The
// panel must be the person's and still open.
func AddTurn(ctx context.Context, q Querier, panelID string, person objectids.UserID) (string, error) {
	turn := uuid.NewString()
	var inserted string
	err := q.QueryRow(ctx, `
		INSERT INTO elitea_auth.admin_assistant_turns (turn_id, panel_id, person_id)
		SELECT $1::uuid, p.id, p.person_id FROM elitea_auth.admin_assistant_panels AS p
		 WHERE p.id = $2::uuid AND p.person_id = $3 AND p.closed_at IS NULL
		   AND p.opened_at + make_interval(secs => $4) > now()
		RETURNING turn_id::text`, turn, panelID, person, MaxLifetime.Seconds()).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrPanelClosed
	}
	if err != nil {
		return "", fmt.Errorf("assistantgrant: add turn: %w", err)
	}
	return inserted, nil
}

// BindExecution names the execution that runs a turn. It binds once.
func BindExecution(ctx context.Context, q Querier, turnID, executionID string) error {
	tag, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_turns SET execution_id = $2
		 WHERE turn_id = $1::uuid AND execution_id IS NULL`, turnID, executionID)
	if err != nil {
		return fmt.Errorf("assistantgrant: bind execution: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNoTurn
	}
	return nil
}

// TurnOwner answers the person a turn of an execution belongs to, for the
// events route: a turn is readable by its own person only.
func TurnOwner(ctx context.Context, q Querier, executionID string) (objectids.UserID, bool, error) {
	var person objectids.UserID
	err := q.QueryRow(ctx,
		`SELECT person_id FROM elitea_auth.admin_assistant_turns WHERE execution_id = $1`, executionID).Scan(&person)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, false, nil
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("assistantgrant: turn owner: %w", err)
	}
	return person, true, nil
}

// ClosePanel closes the panel and ends its grants with the reason. A panel
// that is closed already is not an error.
func ClosePanel(ctx context.Context, q Querier, panelID string, person objectids.UserID, reason Reason) error {
	var id string
	err := q.QueryRow(ctx, `
		UPDATE elitea_auth.admin_assistant_panels SET closed_at = COALESCE(closed_at, now())
		 WHERE id = $1::uuid AND person_id = $2 RETURNING id::text`, panelID, person).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("assistantgrant: close panel: %w", err)
	}
	if _, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_grants SET revoked_at = now(), revoked_reason = $2
		 WHERE panel_id = $1::uuid AND revoked_at IS NULL`, panelID, string(reason)); err != nil {
		return fmt.Errorf("assistantgrant: close panel: revoke grants: %w", err)
	}
	return nil
}

// IssueForExecution issues the credential of the turn that runs in the
// execution, or replaces the one it issued before. It runs in the caller's
// transaction (the row of the turn is locked) so that at most one credential of
// a turn is live. The grant keeps its row, its id and its end: a re-claimed turn
// never lives longer than fifteen minutes from the opening of the panel.
// Nothing is issued for a closed or ended panel, for a session that ended, or
// for a turn whose grant was revoked.
func IssueForExecution(ctx context.Context, q Querier, executionID string) (string, Grant, error) {
	var (
		turn, panel string
		person      objectids.UserID
		session     int64
		opened      time.Time
		closed      *time.Time
		live        bool
		inTime      bool
	)
	err := q.QueryRow(ctx, `
		SELECT t.turn_id::text, p.id::text, p.person_id, p.browser_session_ref, p.opened_at, p.closed_at,
		       EXISTS (SELECT 1 FROM elitea_auth.browser_sessions AS s
		                WHERE s.ref = p.browser_session_ref AND s.user_id = p.person_id
		                  AND s.revoked_at IS NULL AND s.ended_at IS NULL AND s.expires_at > now()),
		       p.opened_at + make_interval(secs => $2) > now()
		  FROM elitea_auth.admin_assistant_turns AS t
		  JOIN elitea_auth.admin_assistant_panels AS p ON p.id = t.panel_id
		 WHERE t.execution_id = $1
		 FOR UPDATE OF t`, executionID, MaxLifetime.Seconds()).Scan(
		&turn, &panel, &person, &session, &opened, &closed, &live, &inTime)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Grant{}, ErrNoTurn
	}
	if err != nil {
		return "", Grant{}, fmt.Errorf("assistantgrant: issue for execution: %w", err)
	}
	if closed != nil || !live || !inTime {
		return "", Grant{}, ErrPanelClosed
	}
	credential, err := newCredential()
	if err != nil {
		return "", Grant{}, err
	}
	grant := Grant{TurnID: turn, Person: person, SessionRef: session}
	// Replace the credential of the live grant of the turn.
	err = q.QueryRow(ctx, `
		UPDATE elitea_auth.admin_assistant_grants SET digest = $2
		 WHERE turn_id = $1::uuid AND revoked_at IS NULL AND expires_at > now()
		RETURNING id::text, created_at, expires_at`, turn, Digest(credential)).Scan(&grant.ID, &grant.CreatedAt, &grant.ExpiresAt)
	if err == nil {
		return credential, grant, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", Grant{}, fmt.Errorf("assistantgrant: replace: %w", err)
	}
	// None is live: a revoked or an ended grant of the turn stays refused, and
	// a turn with no grant yet gets its first.
	var exists bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_grants WHERE turn_id = $1::uuid)`, turn).Scan(&exists); err != nil {
		return "", Grant{}, fmt.Errorf("assistantgrant: issue: %w", err)
	}
	if exists {
		return "", Grant{}, ErrInvalid
	}
	grant.ID = uuid.NewString()
	err = q.QueryRow(ctx, `
		INSERT INTO elitea_auth.admin_assistant_grants
		    (id, turn_id, person_id, browser_session_ref, digest, created_at, expires_at, panel_id)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, now(), $6, $7::uuid)
		RETURNING created_at, expires_at`,
		grant.ID, turn, person, session, Digest(credential), opened.Add(MaxLifetime), panel).Scan(&grant.CreatedAt, &grant.ExpiresAt)
	if err != nil {
		return "", Grant{}, fmt.Errorf("assistantgrant: issue: %w", err)
	}
	return credential, grant, nil
}

// HousekeepPanels removes the panels (and, with them, their turns) that were
// opened more than a day ago.
func HousekeepPanels(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		DELETE FROM elitea_auth.admin_assistant_panels WHERE opened_at < now() - interval '1 day'`)
	if err != nil {
		return 0, fmt.Errorf("assistantgrant: housekeep panels: %w", err)
	}
	return tag.RowsAffected(), nil
}
