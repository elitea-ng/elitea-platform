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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrPanelClosed is an issue for a panel that was closed, ended or ran out of
// its fifteen minutes. Like ErrInvalid it tells a caller nothing more.
var ErrPanelClosed = errors.New("assistantgrant: the panel is closed")

// ErrNoTurn is an issue for an execution that no turn of a panel names.
var ErrNoTurn = errors.New("assistantgrant: no turn of a panel runs in this execution")

// ErrTurnBound is a bind of a turn that already belongs to another run, or of
// a run that already belongs to another turn. Nothing is changed.
var ErrTurnBound = errors.New("assistantgrant: the turn or the run is bound to another")

// ErrTurnPending is a new turn for a panel whose last turn has no run yet.
var ErrTurnPending = errors.New("assistantgrant: the last turn of the panel is not bound yet")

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
		   AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_turns AS u
		                    WHERE u.panel_id = p.id AND u.execution_id IS NULL
		                      AND u.created_at > now() - make_interval(secs => $5))
		RETURNING turn_id::text`, turn, panelID, person, MaxLifetime.Seconds(), ClaimWindow.Seconds()).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		// Closed, or another turn of the panel waits for its run: the claim of a
		// redemption is by conversation, so a panel has one unbound turn at most.
		var open bool
		if qErr := q.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_panels AS p
			                WHERE p.id = $1::uuid AND p.person_id = $2 AND p.closed_at IS NULL
			                  AND p.opened_at + make_interval(secs => $3) > now())`,
			panelID, person, MaxLifetime.Seconds()).Scan(&open); qErr == nil && open {
			return "", ErrTurnPending
		}
		return "", ErrPanelClosed
	}
	if err != nil {
		return "", fmt.Errorf("assistantgrant: add turn: %w", err)
	}
	return inserted, nil
}

// PanelConversation returns the conversation of an open panel of the person,
// and makes it with create the first time. It runs in the caller's transaction
// and holds the panel row, so two turns that start together (on two replicas)
// make ONE conversation: the second finds the first's id.
func PanelConversation(ctx context.Context, tx pgx.Tx, panelID string, person objectids.UserID,
	create func(context.Context) (string, error)) (string, error) {
	var existing *string
	err := tx.QueryRow(ctx, `
		SELECT conversation_id::text FROM elitea_auth.admin_assistant_panels
		 WHERE id = $1::uuid AND person_id = $2 AND closed_at IS NULL
		   AND opened_at + make_interval(secs => $3) > now()
		 FOR UPDATE`, panelID, person, MaxLifetime.Seconds()).Scan(&existing)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrPanelClosed
	}
	if err != nil {
		return "", fmt.Errorf("assistantgrant: read the panel conversation: %w", err)
	}
	if existing != nil {
		return *existing, nil
	}
	id, err := create(ctx)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE elitea_auth.admin_assistant_panels SET conversation_id = $2::uuid WHERE id = $1::uuid`, panelID, id); err != nil {
		return "", fmt.Errorf("assistantgrant: write the panel conversation: %w", err)
	}
	return id, nil
}

// BindExecution names the execution that runs a turn. It binds once, and a
// second bind of the same execution is not an error: the worker's redemption may
// have taken the turn first (see IssueForExecution). A turn that belongs to
// another run, or a run that belongs to another turn, answers ErrTurnBound and
// changes nothing; a turn that does not exist (it was dropped) answers ErrNoTurn.
func BindExecution(ctx context.Context, q Querier, turnID, executionID string) error {
	tag, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_turns SET execution_id = $2
		 WHERE turn_id = $1::uuid AND (execution_id IS NULL OR execution_id = $2)`, turnID, executionID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrTurnBound
	}
	if err != nil {
		return fmt.Errorf("assistantgrant: bind execution: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_turns WHERE turn_id = $1::uuid)`, turnID).Scan(&exists); err != nil {
		return fmt.Errorf("assistantgrant: bind execution: %w", err)
	}
	if exists {
		return ErrTurnBound
	}
	return ErrNoTurn
}

// DropTurn removes a turn that no execution runs. The start route calls it when
// the bind failed after the run started: with no turn, the run's redemption is
// refused and the run ends by itself, with no grant. A turn already bound stays.
func DropTurn(ctx context.Context, q Querier, turnID string) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM elitea_auth.admin_assistant_turns WHERE turn_id = $1::uuid AND execution_id IS NULL`, turnID); err != nil {
		return fmt.Errorf("assistantgrant: drop turn: %w", err)
	}
	return nil
}

// ClaimWindow is how long an unbound turn may wait for its execution to be
// named. The start route binds a turn right after the run is admitted, and a
// worker may redeem the run before that bind is written: the redemption then
// takes the unbound turn of the run's own conversation, inside this window, so
// no redemption has to be retried and no grant is issued for a run that no open
// panel asked for.
const ClaimWindow = 2 * time.Minute

// claimUnbound binds to the execution the oldest unbound turn whose panel's
// conversation is the conversation of the run, and which is the actor's own.
// Main knows the conversation of the run from the execution it admitted
// (elitea_runtime.agent_execution_jobs.client_stream_id), never from the worker.
// Two panels have two conversations, so a run never takes the turn of the other
// panel; a panel holds one unbound turn at most (AddTurn). The statement WAITS
// for a turn row that BindExecution holds (bounded by the statement timeout)
// and then finds it bound to this very run, rather than skipping it and
// leaving the run with no turn.
func claimUnbound(ctx context.Context, q Querier, executionID string, person objectids.UserID) error {
	_, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_turns SET execution_id = $1
		 WHERE NOT EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_turns WHERE execution_id = $1)
		   AND turn_id = (SELECT t.turn_id FROM elitea_auth.admin_assistant_turns AS t
		                    JOIN elitea_auth.admin_assistant_panels AS p ON p.id = t.panel_id
		                   WHERE t.execution_id IS NULL AND t.person_id = $2
		                     AND t.created_at > now() - make_interval(secs => $3)
		                     AND p.conversation_id IS NOT NULL
		                     AND p.conversation_id::text IN (SELECT j.client_stream_id
		                                                       FROM elitea_runtime.agent_execution_jobs AS j
		                                                      WHERE j.execution_id = $1)
		                   ORDER BY t.created_at LIMIT 1 FOR UPDATE OF t)`,
		executionID, person, ClaimWindow.Seconds())
	if err != nil {
		return fmt.Errorf("assistantgrant: claim an unbound turn: %w", err)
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
//
// The execution is the person's own: a turn is found by its execution, and when
// the start route has not bound it yet the unbound turn of the run's own
// conversation is bound here (claimUnbound).
func IssueForExecution(ctx context.Context, q Querier, executionID string, actor objectids.UserID) (string, Grant, error) {
	if err := claimUnbound(ctx, q, executionID, actor); err != nil {
		return "", Grant{}, err
	}
	// The panel row is locked before the turn row, and held to the end of the
	// caller's transaction: ClosePanel, AddTurn (its foreign key) and the cascade
	// of HousekeepPanels take the panel first as well. A close that commits after
	// this lock revokes the grant inserted below, and a close that committed
	// before it is read below, because the statement that follows takes a new
	// snapshot after the lock is granted.
	if _, err := q.Exec(ctx, `
		SELECT 1 FROM elitea_auth.admin_assistant_panels
		 WHERE id = (SELECT panel_id FROM elitea_auth.admin_assistant_turns WHERE execution_id = $1 AND person_id = $2)
		 FOR UPDATE`, executionID, actor); err != nil {
		return "", Grant{}, fmt.Errorf("assistantgrant: lock the panel: %w", err)
	}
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
		 WHERE t.execution_id = $1 AND t.person_id = $3
		 FOR UPDATE OF t`, executionID, MaxLifetime.Seconds(), actor).Scan(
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

// NoteResponse keeps the chat message the run of a turn answers in, so that the
// close of the panel can stop a run that still goes on.
func NoteResponse(ctx context.Context, q Querier, turnID, responseMessageID string) error {
	if _, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_turns SET response_message_id = $2 WHERE turn_id = $1::uuid`,
		turnID, responseMessageID); err != nil {
		return fmt.Errorf("assistantgrant: note response: %w", err)
	}
	return nil
}

// Running is a run that may still go on in a panel that closed.
type Running struct {
	Panel             string
	Person            objectids.UserID
	ResponseMessageID string
}

// RunningOfPanel answers the runs of the turns of a panel (the newest few),
// for the stop that follows its close. It cannot tell a run that ended from one
// that goes on: stopping an ended run is the stop use case's no-op.
func RunningOfPanel(ctx context.Context, q RowsQuerier, panelID string) ([]Running, error) {
	return runningWhere(ctx, q, `t.panel_id = $1::uuid`, panelID)
}

// EndPanelsOfTime closes the panels that ran out of their fifteen minutes and
// ends their grants, and answers the runs that may still go on in them. The
// grants end by their own date in any case; this makes the end explicit and
// names the runs to stop.
func EndPanelsOfTime(ctx context.Context, q RowsQuerier) ([]Running, error) {
	rows, err := q.Query(ctx, `
		UPDATE elitea_auth.admin_assistant_panels SET closed_at = now()
		 WHERE closed_at IS NULL AND opened_at + make_interval(secs => $1) <= now()
		RETURNING id::text`, MaxLifetime.Seconds())
	if err != nil {
		return nil, fmt.Errorf("assistantgrant: end panels of time: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("assistantgrant: end panels of time: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistantgrant: end panels of time: %w", err)
	}
	var all []Running
	for _, id := range ids {
		if _, err := q.Exec(ctx, `
			UPDATE elitea_auth.admin_assistant_grants SET revoked_at = now(), revoked_reason = $2
			 WHERE panel_id = $1::uuid AND revoked_at IS NULL`, id, string(PanelClose)); err != nil {
			return all, fmt.Errorf("assistantgrant: end panels of time: revoke grants: %w", err)
		}
		running, err := RunningOfPanel(ctx, q, id)
		if err != nil {
			return all, err
		}
		all = append(all, running...)
	}
	return all, nil
}

// RowsQuerier is a Querier that can also read several rows: a pool or a
// transaction.
type RowsQuerier interface {
	Querier
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// MaxOpenPanels is the most panels one person keeps open; opening one more
// closes the oldest.
const MaxOpenPanels = 5

// CloseOldest closes the person's oldest open panels so that at most keep stay
// open, ends their grants, and answers the runs that may still go on in them.
func CloseOldest(ctx context.Context, q RowsQuerier, person objectids.UserID, keep int) ([]Running, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text FROM elitea_auth.admin_assistant_panels
		 WHERE person_id = $1 AND closed_at IS NULL
		 ORDER BY opened_at DESC OFFSET $2`, person, keep)
	if err != nil {
		return nil, fmt.Errorf("assistantgrant: close oldest: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("assistantgrant: close oldest: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistantgrant: close oldest: %w", err)
	}
	var all []Running
	for _, id := range ids {
		running, err := RunningOfPanel(ctx, q, id)
		if err != nil {
			return all, err
		}
		if err := ClosePanel(ctx, q, id, person, PanelClose); err != nil {
			return all, err
		}
		all = append(all, running...)
	}
	return all, nil
}

func runningWhere(ctx context.Context, q RowsQuerier, where string, arg any) ([]Running, error) {
	rows, err := q.Query(ctx, `
		SELECT t.panel_id::text, t.person_id, t.response_message_id
		  FROM elitea_auth.admin_assistant_turns AS t
		 WHERE `+where+` AND t.execution_id IS NOT NULL AND t.response_message_id IS NOT NULL
		 ORDER BY t.created_at DESC LIMIT 3`, arg)
	if err != nil {
		return nil, fmt.Errorf("assistantgrant: running turns: %w", err)
	}
	defer rows.Close()
	var out []Running
	for rows.Next() {
		var r Running
		if err := rows.Scan(&r.Panel, &r.Person, &r.ResponseMessageID); err != nil {
			return nil, fmt.Errorf("assistantgrant: running turns: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
