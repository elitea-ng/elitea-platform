package response

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The governance entry of a throttle (ADR-0041 decision 4). The gateway
// reads every rate_limit row of the table; a user-scoped one counts per
// user (RateClassUser).
const (
	GovernanceSection = "governance"
	GovernanceType    = "rate_limit"
	// GovernanceNamePrefix and the response id name the entry; the name is
	// unique per (section, type), so one response has one entry.
	GovernanceNamePrefix = "security-signal-response-"
)

// GovernanceName is the entry name of one response.
func GovernanceName(responseID objectids.ObjectID) string {
	return GovernanceNamePrefix + responseID.String()
}

// GovernanceData is the entry's data: the person and the ceiling.
func GovernanceData(userID objectids.UserID, requestsPerMin int64) map[string]any {
	return map[string]any{
		"scope":      map[string]any{"user_ids": []any{userID}},
		"rate_limit": map[string]any{"requests_per_min": requestsPerMin},
	}
}

const (
	governancePresentSQL = `SELECT to_regclass('gateway.governance_config') IS NOT NULL`
	userExistsSQL        = `SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`
	insertGovernanceSQL  = `
INSERT INTO gateway.governance_config (type, section, name, data, enabled)
VALUES ($1, $2, $3, $4::jsonb, true)
ON CONFLICT (section, type, name) DO UPDATE SET data = EXCLUDED.data, enabled = true, updated_at = now()
RETURNING id::text`
	deleteGovernanceSQL = `DELETE FROM gateway.governance_config WHERE id = $1::uuid`
)

// insertResponseSQL starts a response. A second active response of the
// kind for the person, or a second start of the kind from one derived
// signal, inserts nothing (the unique indexes of shared 0379).
const insertResponseSQL = `
INSERT INTO elitea_runtime.security_signal_responses
    (kind, target_user_id, cause, rule_id, cause_event_id, cause_project_id, requests_per_min,
     started_at, expires_at, started_by_user_id)
VALUES ($1, $2, $3, nullif($4::text, ''), $5::text::uuid, $6, $7, $8, $9, $10)
ON CONFLICT DO NOTHING
RETURNING id`

const setGovernanceSQL = `
UPDATE elitea_runtime.security_signal_responses SET governance_id = $2::uuid WHERE id = $1`

const responseColumns = `
r.id, r.kind, coalesce(r.target_user_id, '00000000-0000-0000-0000-000000000000'::uuid), r.cause, coalesce(r.rule_id, ''), r.cause_event_id::text,
r.cause_project_id, coalesce(r.requests_per_min, 0), r.started_at, r.expires_at, r.ended_at,
coalesce(r.ended_by, ''), coalesce(r.governance_id::text, ''), r.end_failures`

const lockResponseSQL = `SELECT` + responseColumns + `
  FROM elitea_runtime.security_signal_responses AS r WHERE r.id = $1 FOR UPDATE`

const endResponseSQL = `
UPDATE elitea_runtime.security_signal_responses
   SET ended_at = $2, ended_by = $3, ended_by_user_id = $4
 WHERE id = $1 AND ended_at IS NULL`

// sameManualSQL is the active manual response of the kind that the
// operator started from the signal for the person.
const sameManualSQL = `SELECT` + responseColumns + `
  FROM elitea_runtime.security_signal_responses AS r
 WHERE r.kind = $1 AND r.target_user_id = $2 AND r.cause = 'manual' AND r.cause_event_id = $3::text::uuid
   AND r.started_by_user_id = $4 AND r.ended_at IS NULL`

// subjectSQL is the person's subject surrogate, as the list reads it.
const subjectSQL = `
SELECT coalesce((SELECT s.surrogate::text FROM elitea_runtime.security_signal_subjects AS s
                  WHERE s.user_id = $1 AND NOT s.erasure_pending), '')`

const countEndFailureSQL = `
UPDATE elitea_runtime.security_signal_responses SET end_failures = end_failures + 1
 WHERE id = $1 AND ended_at IS NULL`

func scanResponse(row pgx.Row) (Response, error) {
	var r Response
	// The nil GUID is the platform: the column is NOT NULL.
	var cause *uuid.UUID
	err := row.Scan(&r.ID, &r.Kind, &r.TargetUserID, &r.Cause, &r.RuleID, &r.CauseEventID, &cause,
		&r.RequestsPerMin, &r.StartedAt, &r.ExpiresAt, &r.EndedAt, &r.EndedBy, &r.GovernanceID, &r.EndFailures)
	if cause != nil && *cause != uuid.Nil {
		r.CauseProjectID = objectids.ProjectID(*cause)
	}
	return r, err
}

// start is one response to start.
type start struct {
	kind           string
	userID         objectids.UserID
	cause          string
	ruleID         string
	causeEventID   string
	causeProjectID objectids.ProjectID
	binding        rules.ResponseBinding
	operatorID     objectids.UserID
	at             time.Time
}

// insert writes the response row and, for a throttle, its governance
// entry. ok is false when a response of the kind is already active for the
// person (or the derived signal already started the kind).
func insert(ctx context.Context, tx pgx.Tx, s start) (Response, bool, error) {
	var rpm *int64
	if s.kind == KindThrottleUser {
		v := s.binding.RPM()
		rpm = &v
		var present bool
		if err := tx.QueryRow(ctx, governancePresentSQL).Scan(&present); err != nil {
			return Response{}, false, fmt.Errorf("read the governance table: %w", err)
		}
		if !present {
			return Response{}, false, fmt.Errorf("%w: no gateway governance table", ErrUnavailable)
		}
		// The gateway write's own check (checkThrottleIDsExist): a
		// throttle on a user that does not exist never matches.
		var exists bool
		if err := tx.QueryRow(ctx, userExistsSQL, s.userID).Scan(&exists); err != nil {
			return Response{}, false, fmt.Errorf("read the user: %w", err)
		}
		if !exists {
			return Response{}, false, ErrNoSubject
		}
	}
	started := s.at.UTC()
	expires := started.Add(s.binding.Duration())
	var operator *objectids.UserID
	if s.operatorID.Valid() {
		operator = &s.operatorID
	}
	// The platform is the nil GUID: the column cannot be NULL.
	causeProject := uuid.Nil
	if s.causeProjectID.Valid() {
		causeProject = uuid.UUID(s.causeProjectID)
	}
	var id objectids.ObjectID
	err := tx.QueryRow(ctx, insertResponseSQL, s.kind, s.userID, s.cause, s.ruleID, s.causeEventID, causeProject,
		rpm, started, expires, operator).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Response{}, false, nil
	}
	if err != nil {
		return Response{}, false, fmt.Errorf("insert the response: %w", err)
	}
	r := Response{
		ID: id, Kind: s.kind, TargetUserID: s.userID, Cause: s.cause, RuleID: s.ruleID, CauseEventID: s.causeEventID,
		CauseProjectID: s.causeProjectID, StartedAt: started, ExpiresAt: expires,
	}
	if rpm != nil {
		r.RequestsPerMin = *rpm
		data, err := json.Marshal(GovernanceData(s.userID, *rpm))
		if err != nil {
			return Response{}, false, err
		}
		if err := tx.QueryRow(ctx, insertGovernanceSQL, GovernanceType, GovernanceSection, GovernanceName(id), data).
			Scan(&r.GovernanceID); err != nil {
			return Response{}, false, fmt.Errorf("write the governance entry: %w", err)
		}
		if _, err := tx.Exec(ctx, setGovernanceSQL, id, r.GovernanceID); err != nil {
			return Response{}, false, fmt.Errorf("record the governance entry: %w", err)
		}
	}
	return r, true, nil
}

// end ends one locked active response: deletes its governance entry and
// stamps the end. at is the end's time (the expires_at of an expiry).
func end(ctx context.Context, tx pgx.Tx, r *Response, endedBy string, operatorID objectids.UserID, at time.Time) error {
	if r.GovernanceID != "" {
		// Probed, not tolerated: a failed statement would abort the
		// transaction the end is stamped in.
		var present bool
		if err := tx.QueryRow(ctx, governancePresentSQL).Scan(&present); err != nil {
			return fmt.Errorf("read the governance table: %w", err)
		}
		if present {
			if _, err := tx.Exec(ctx, deleteGovernanceSQL, r.GovernanceID); err != nil {
				return fmt.Errorf("delete the governance entry: %w", err)
			}
		}
	}
	var operator *objectids.UserID
	if operatorID.Valid() {
		operator = &operatorID
	}
	at = at.UTC()
	tag, err := tx.Exec(ctx, endResponseSQL, r.ID, at, endedBy, operator)
	if err != nil {
		return fmt.Errorf("end the response: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrEnded
	}
	r.EndedAt, r.EndedBy = &at, endedBy
	return nil
}

func undefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// View is one response as the admin list shows it (v2.yaml
// SecuritySignalResponse): the person by the subject surrogate, never a
// user id.
type View struct {
	ID             objectids.ObjectID
	Kind           string
	Cause          string
	RuleID         string
	CauseSignalID  string
	TargetSubject  string
	RequestsPerMin int64
	StartedAt      time.Time
	ExpiresAt      time.Time
	EndedAt        *time.Time
	EndedBy        string
	EndFailures    int
}

// Active is true while the response has not ended.
func (v View) Active() bool { return v.EndedAt == nil }

// ListRecent is how far back the list reads ended responses.
const ListRecent = 7 * 24 * time.Hour

// MaxList bounds the list.
const MaxList = 200

const listSQL = `
SELECT r.id, r.kind, r.cause, coalesce(r.rule_id, ''), r.cause_event_id::text, coalesce(s.surrogate::text, ''),
       coalesce(r.requests_per_min, 0), r.started_at, r.expires_at, r.ended_at, coalesce(r.ended_by, ''),
       r.end_failures
  FROM elitea_runtime.security_signal_responses AS r
  LEFT JOIN elitea_runtime.security_signal_subjects AS s
         ON s.user_id = r.target_user_id AND NOT s.erasure_pending
 WHERE r.ended_at IS NULL OR (NOT $1 AND r.ended_at > $2)
 ORDER BY r.ended_at IS NOT NULL, r.started_at DESC, r.seq DESC
 LIMIT $3`

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// List reads the active responses and, unless activeOnly, those ended in
// the last ListRecent before now.
func List(ctx context.Context, q Querier, activeOnly bool, now time.Time) ([]View, error) {
	rows, err := q.Query(ctx, listSQL, activeOnly, now.Add(-ListRecent), MaxList)
	if err != nil {
		return nil, fmt.Errorf("list the security signal responses: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (View, error) {
		var v View
		err := row.Scan(&v.ID, &v.Kind, &v.Cause, &v.RuleID, &v.CauseSignalID, &v.TargetSubject, &v.RequestsPerMin,
			&v.StartedAt, &v.ExpiresAt, &v.EndedAt, &v.EndedBy, &v.EndFailures)
		return v, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the security signal responses: %w", err)
	}
	return out, nil
}

// admissionSQL is the admission of a run: the first generation's
// admitted_at of its root execution; NULL for a run with no row yet (one
// being admitted now).
const admissionSQL = `
SELECT min(j.admitted_at) FROM elitea_runtime.execution_jobs AS j WHERE j.execution_id = $1`

// escalatedAtSQL is true when the person has a require_approval response
// that was active at $2: started at or before it and not ended (nor
// expired) by then.
const escalatedAtSQL = `
SELECT EXISTS (
    SELECT 1 FROM elitea_runtime.security_signal_responses AS r
     WHERE r.kind = 'require_approval' AND r.target_user_id = $1
       AND r.started_at <= $2
       AND $2 < least(coalesce(r.ended_at, r.expires_at), r.expires_at))`

// coveredAtSQL is true when any person has a require_approval response
// that was active at $1: the dispatch's cheap check, read before the run's
// person is.
const coveredAtSQL = `
SELECT EXISTS (
    SELECT 1 FROM elitea_runtime.security_signal_responses AS r
     WHERE r.kind = 'require_approval'
       AND r.started_at <= $1
       AND $1 < least(coalesce(r.ended_at, r.expires_at), r.expires_at))`

// RowQuerier is a pool or a transaction.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Escalations reads the approval escalations for the approval policy
// (workerapprovalpolicy.EscalationReader).
type Escalations struct {
	db  RowQuerier
	now func() time.Time
}

// NewEscalations reads through db (a pool).
func NewEscalations(db RowQuerier) *Escalations {
	return &Escalations{db: db, now: time.Now}
}

// WithClock sets the clock of a run with no admission row yet (tests).
func (e *Escalations) WithClock(now func() time.Time) *Escalations {
	if now != nil {
		e.now = now
	}
	return e
}

// ApprovalEscalated answers whether a run of userID admitted as
// executionID runs under a require_approval response: the response was
// active at the run's admission, so a run in flight keeps the policy it
// was admitted under. A database without the tables (shared 0379 not
// applied) has none.
func (e *Escalations) ApprovalEscalated(ctx context.Context, userID objectids.UserID, executionID string) (bool, error) {
	if e == nil || e.db == nil || !userID.Valid() {
		return false, nil
	}
	at, err := e.admission(ctx, executionID)
	if err != nil {
		return false, err
	}
	return e.EscalatedAt(ctx, userID, at)
}

// AnyEscalated answers whether any person had a require_approval response
// active at the admission of executionID: when false, no run admitted then
// is escalated, and the dispatch reads no person. A database without the
// tables has none.
func (e *Escalations) AnyEscalated(ctx context.Context, executionID string) (bool, error) {
	if e == nil || e.db == nil {
		return false, nil
	}
	at, err := e.admission(ctx, executionID)
	if err != nil {
		return false, err
	}
	return e.CoveredAt(ctx, at)
}

// CoveredAt answers whether any person had a require_approval response
// active at at.
func (e *Escalations) CoveredAt(ctx context.Context, at time.Time) (bool, error) {
	if e == nil || e.db == nil {
		return false, nil
	}
	var covered bool
	if err := e.db.QueryRow(ctx, coveredAtSQL, at.UTC()).Scan(&covered); err != nil {
		if undefinedTable(err) {
			return false, nil
		}
		return false, fmt.Errorf("read the approval escalations: %w", err)
	}
	return covered, nil
}

// admission is the admission of a run: its first admitted_at, or now for
// a run with no row yet (one being admitted now).
func (e *Escalations) admission(ctx context.Context, executionID string) (time.Time, error) {
	at := e.now()
	if executionID == "" {
		return at, nil
	}
	var admitted *time.Time
	if err := e.db.QueryRow(ctx, admissionSQL, executionID).Scan(&admitted); err != nil && !undefinedTable(err) {
		return time.Time{}, fmt.Errorf("read the run's admission: %w", err)
	}
	if admitted != nil {
		at = *admitted
	}
	return at, nil
}

// EscalatedAt answers whether userID had a require_approval response
// active at at.
func (e *Escalations) EscalatedAt(ctx context.Context, userID objectids.UserID, at time.Time) (bool, error) {
	if e == nil || e.db == nil || !userID.Valid() {
		return false, nil
	}
	var escalated bool
	if err := e.db.QueryRow(ctx, escalatedAtSQL, userID, at.UTC()).Scan(&escalated); err != nil {
		if undefinedTable(err) {
			return false, nil
		}
		return false, fmt.Errorf("read the approval escalations: %w", err)
	}
	return escalated, nil
}
