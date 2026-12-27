// Package approvals keeps the approval of a critical plan that a client applies
// (ADR-0064 section 5, "The approval page of a critical plan" and "Rules for the
// critical apply from the client"; issues 3836 and 3837).
//
// The person of the plan signs in again on Main's plan page (freshauth), types
// the name of the target and gives a reason; that records ONE row of
// elitea_auth.plan_approvals. The client then calls apply_plan with its standing
// token, and the step that takes the lease of the plan consumes the row in the
// same transaction, by one conditional UPDATE (Consume).
//
// What an approval is bound to, and what Consume checks in the one statement:
// the plan, the person, the client, the OAuth grant (the device session of the
// client), the digest of the plan content the person saw, and five minutes from
// the authentication instant. A row is consumed once. One authentication
// instant of a person approves one plan: the database refuses a second row with
// the same instant.
//
// Nothing outside Consume makes a Consumed, and the admission function reads the
// exception for a critical entry from nothing else (steprunner.Step.Approval).
package approvals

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

// Window is how long an approval holds from the authentication instant.
const Window = 5 * time.Minute

// Skew is how much earlier than the start of the request an authentication
// instant may be (the clocks of an identity provider and of Main). It is
// 60 seconds, not the five minutes of a recent sign-in.
const Skew = 60 * time.Second

// ConsumedRetention is how long a consumed approval is kept: the audit rows of
// the apply quote its id, and the row says who signed in and when.
const ConsumedRetention = 90 * 24 * time.Hour

// querier is what the store needs of a pool or of a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// The reasons a consume is refused. They are the closed reasons of the security
// signal and of the audit row.
const (
	ReasonRequired   = "approval_required"
	ReasonExpired    = "approval_expired"
	ReasonUsed       = "approval_used"
	ReasonChanged    = "approval_changed"
	ReasonOtherGrant = "approval_other_grant"
)

// RefusedError is a consume that found no approval to take.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "approvals: refused: " + e.Reason }

// ErrInstantReused is an approval whose authentication instant already approved
// another plan of the person.
var ErrInstantReused = errors.New("approvals: this sign-in already approved another plan")

// ErrNoRequest is a completion that matches no open request of this person,
// browser session, plan and content.
var ErrNoRequest = errors.New("approvals: no open request matches")

// Approval is a row, as the plan page shows it.
type Approval struct {
	ID              string
	PlanID          string
	PersonID        objectids.UserID
	ClientID        string
	TokenID         string
	PlanDigest      string
	FlowID          string
	ReasonCode      string
	Reason          string
	RequestedAt     time.Time
	AuthenticatedAt *time.Time
	ExpiresAt       time.Time
	ConsumedAt      *time.Time
}

// Approved reports whether the person signed in.
func (a Approval) Approved() bool { return a.AuthenticatedAt != nil }

// Consumed is the proof that THIS call took an approval: only Consume makes one.
// The step runner lets a critical entry through for a step that carries one, and
// for nothing else.
type Consumed struct {
	id              string
	authenticatedAt time.Time
	reasonCode      string
	reason          string
}

// ID is the approval that was consumed.
func (c *Consumed) ID() string {
	if c == nil {
		return ""
	}
	return c.id
}

// AuthenticatedAt is the authentication instant the approval stands on.
func (c *Consumed) AuthenticatedAt() time.Time { return c.authenticatedAt }

// ReasonCode and Reason are what the person gave on the page.
func (c *Consumed) ReasonCode() string { return c.reasonCode }

// Reason is the text of the reason.
func (c *Consumed) Reason() string { return c.reason }

// Valid reports whether the value is the product of a consume.
func (c *Consumed) Valid() bool { return c != nil && c.id != "" }

// Request is a request of a person to approve a plan, made before they leave for
// the sign-in.
type Request struct {
	PlanID        string
	PersonID      objectids.UserID
	ClientID      string
	TokenID       string
	SessionDigest string
	PlanDigest    string
	FlowID        string
	ReasonCode    string
	Reason        string
	At            time.Time
	ExpiresAt     time.Time
}

// Open records a request, in place of a request of the plan that is still open
// (a plan has one). It answers the id.
func Open(ctx context.Context, q querier, r Request) (string, error) {
	id := uuid.NewString()
	if _, err := q.Exec(ctx, `DELETE FROM elitea_auth.plan_approvals WHERE plan_id = $1 AND consumed_at IS NULL`, r.PlanID); err != nil {
		return "", err
	}
	_, err := q.Exec(ctx, `
		INSERT INTO elitea_auth.plan_approvals
		    (id, plan_id, person_id, client_id, token_id, session_digest, plan_digest, flow_id, reason_code, reason, requested_at, expires_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8::uuid, $9, $10, $11, $12)`,
		id, r.PlanID, r.PersonID, r.ClientID, r.TokenID, r.SessionDigest, r.PlanDigest, r.FlowID, r.ReasonCode, r.Reason, r.At, r.ExpiresAt)
	if err != nil {
		return "", err
	}
	return id, nil
}

// Complete turns the request of a flow into an approval, once, for the
// authentication instant the sign-in proved. The statement names every part the
// request is bound to. A second plan with the same instant is refused by the
// unique index (ErrInstantReused).
func Complete(ctx context.Context, q querier, flowID string, person objectids.UserID, sessionDigest, planID, planDigest string, at time.Time) (Approval, error) {
	row := q.QueryRow(ctx, `
		UPDATE elitea_auth.plan_approvals
		   SET authenticated_at = $6::timestamptz, expires_at = $6::timestamptz + make_interval(secs => $7)
		 WHERE flow_id = $1::uuid AND person_id = $2 AND session_digest = $3 AND plan_id = $4 AND plan_digest = $5
		   AND authenticated_at IS NULL AND consumed_at IS NULL AND expires_at > now()
		RETURNING `+columns, flowID, person, sessionDigest, planID, planDigest, at, Window.Seconds())
	approval, err := scan(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, ErrNoRequest
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Approval{}, ErrInstantReused
	}
	var check *pgconn.PgError
	if errors.As(err, &check) && check.Code == "23514" {
		// The instant is outside the window of the request (an old sign-in).
		return Approval{}, ErrInstantOutOfWindow
	}
	return approval, err
}

// ErrInstantOutOfWindow is an authentication instant earlier than the request
// less the skew.
var ErrInstantOutOfWindow = errors.New("approvals: the sign-in is older than the request")

const columns = `id::text, plan_id, person_id, client_id, token_id, plan_digest, flow_id::text, reason_code, reason,
	requested_at, authenticated_at, expires_at, consumed_at`

func scan(row pgx.Row) (Approval, error) {
	var a Approval
	err := row.Scan(&a.ID, &a.PlanID, &a.PersonID, &a.ClientID, &a.TokenID, &a.PlanDigest, &a.FlowID, &a.ReasonCode, &a.Reason,
		&a.RequestedAt, &a.AuthenticatedAt, &a.ExpiresAt, &a.ConsumedAt)
	return a, err
}

// Find reads the approval or request of a plan that is still open. ok is false
// when there is none.
func Find(ctx context.Context, q querier, planID string) (Approval, bool, error) {
	a, err := scan(q.QueryRow(ctx, `SELECT `+columns+` FROM elitea_auth.plan_approvals WHERE plan_id = $1 AND consumed_at IS NULL`, planID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, false, nil
	}
	return a, err == nil, err
}

// Binding is what a consume must find the approval bound to.
type Binding struct {
	PlanID     string
	PersonID   objectids.UserID
	ClientID   string
	TokenID    string
	PlanDigest string
}

// Consume takes the approval of the plan, once, in the transaction of the
// caller, and answers the proof. It is ONE conditional UPDATE: the approval must
// be signed in, unused, within its five minutes, and bound to this plan, person,
// client, grant and content. When it takes none, the answer is a *RefusedError
// that says which part did not hold; the statement changed nothing.
func Consume(ctx context.Context, q querier, b Binding) (*Consumed, error) {
	var c Consumed
	var at time.Time
	err := q.QueryRow(ctx, `
		UPDATE elitea_auth.plan_approvals
		   SET consumed_at = now()
		 WHERE plan_id = $1 AND person_id = $2 AND client_id = $3 AND token_id = $4 AND plan_digest = $5
		   AND authenticated_at IS NOT NULL AND consumed_at IS NULL AND expires_at > now()
		RETURNING id::text, authenticated_at, reason_code, reason`,
		b.PlanID, b.PersonID, b.ClientID, b.TokenID, b.PlanDigest).Scan(&c.id, &at, &c.reasonCode, &c.reason)
	if err == nil {
		c.authenticatedAt = at
		return &c, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return nil, diagnose(ctx, q, b)
}

// diagnose says why a consume took nothing. It reads and changes nothing, and
// the answer is always a refusal.
func diagnose(ctx context.Context, q querier, b Binding) error {
	var (
		person                            objectids.UserID
		client, token, digest             string
		signedIn, consumed, expiredBefore bool
	)
	err := q.QueryRow(ctx, `
		SELECT person_id, client_id, token_id, plan_digest, authenticated_at IS NOT NULL, consumed_at IS NOT NULL, expires_at <= now()
		  FROM elitea_auth.plan_approvals WHERE plan_id = $1
		 ORDER BY consumed_at IS NULL DESC, requested_at DESC LIMIT 1`, b.PlanID).
		Scan(&person, &client, &token, &digest, &signedIn, &consumed, &expiredBefore)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &RefusedError{Reason: ReasonRequired}
	case err != nil:
		return err
	case person != b.PersonID || client != b.ClientID || token != b.TokenID:
		return &RefusedError{Reason: ReasonOtherGrant}
	case consumed:
		return &RefusedError{Reason: ReasonUsed}
	case !signedIn:
		return &RefusedError{Reason: ReasonRequired}
	case digest != b.PlanDigest:
		return &RefusedError{Reason: ReasonChanged}
	case expiredBefore:
		return &RefusedError{Reason: ReasonExpired}
	}
	return &RefusedError{Reason: ReasonRequired}
}

// Resume answers the proof of an approval that an earlier lease of the SAME
// apply consumed: a lease that ran out is taken over by the grant that holds
// the plan, and the plan does not need a second approval for steps that were
// approved once. It consumes nothing; a missing, other-grant or other-content
// approval is a refusal.
func Resume(ctx context.Context, q querier, b Binding) (*Consumed, error) {
	var c Consumed
	var at time.Time
	err := q.QueryRow(ctx, `
		SELECT id::text, authenticated_at, reason_code, reason FROM elitea_auth.plan_approvals
		 WHERE plan_id = $1 AND person_id = $2 AND client_id = $3 AND token_id = $4 AND plan_digest = $5
		   AND authenticated_at IS NOT NULL AND consumed_at IS NOT NULL`,
		b.PlanID, b.PersonID, b.ClientID, b.TokenID, b.PlanDigest).Scan(&c.id, &at, &c.reasonCode, &c.reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &RefusedError{Reason: ReasonRequired}
	}
	if err != nil {
		return nil, err
	}
	c.authenticatedAt = at
	return &c, nil
}

// Grant is the client's name and when its grant was made, for the page.
type Grant struct {
	ClientName string
	GrantedAt  time.Time
}

// ReadGrant reads the name of the client and the time of the grant (the device
// session) a plan was made under. ok is false for a grant that is not live.
func ReadGrant(ctx context.Context, q querier, person objectids.UserID, clientID, tokenID string) (Grant, bool, error) {
	token, err := objectids.ParseTokenID(tokenID)
	if err != nil || !token.Valid() {
		return Grant{}, false, nil
	}
	var g Grant
	err = q.QueryRow(ctx, `
		SELECT COALESCE(c.display_name, s.client_id), s.created_at
		  FROM elitea_auth.native_sessions AS s
		  LEFT JOIN elitea_auth.native_clients AS c ON c.client_id = s.client_id
		 WHERE s.token_id = $1 AND s.user_id = $2 AND s.client_id = $3 AND s.revoked_at IS NULL
		   AND (s.expires_at IS NULL OR s.expires_at > now())`, token, person, clientID).Scan(&g.ClientName, &g.GrantedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, false, nil
	}
	return g, err == nil, err
}

// EraseUsers removes the rows of deleted people, in the transaction that deletes
// their accounts (the table has no foreign key to them).
func EraseUsers(ctx context.Context, q querier, users []objectids.UserID) (int64, error) {
	if len(users) == 0 {
		return 0, nil
	}
	tag, err := q.Exec(ctx, `DELETE FROM elitea_auth.plan_approvals WHERE person_id = ANY($1::uuid[])`, objectids.PGs(users))
	if err != nil {
		return 0, fmt.Errorf("approvals: erase the approvals of deleted people: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Housekeep deletes the requests that were never answered and ended a day ago,
// the approvals that expired unused a day ago, and the consumed ones past
// ConsumedRetention.
func Housekeep(ctx context.Context, q querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		DELETE FROM elitea_auth.plan_approvals
		 WHERE (consumed_at IS NULL AND expires_at < now() - interval '1 day')
		    OR (consumed_at IS NOT NULL AND consumed_at < now() - make_interval(secs => $1))`, ConsumedRetention.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
