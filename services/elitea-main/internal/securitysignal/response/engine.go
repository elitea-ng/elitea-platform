package response

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// Engine defaults.
const (
	// Interval is the cadence of a pass: the gateway's governance reload.
	Interval = 30 * time.Second
	// Overlap is how far below the cursor a pass reads again, for derived
	// rows whose transaction committed after a later row's.
	Overlap = time.Minute
	// batch bounds the derived rows of one pass; the rest wait for the
	// next.
	batch = 200
	// sweepBatch bounds the ends of one sweep.
	sweepBatch = 200
	// evaluationRetention is how long an evaluation row is kept.
	evaluationRetention = 7 * 24 * time.Hour
	// StaleAfter is how old a derived signal may be when a pass evaluates
	// it and still start a response: a backlog after an outage restricts
	// nobody for activity that ended long ago.
	StaleAfter = 10 * time.Minute
)

// lockKey is the engine's advisory lock: one replica works at a time. The
// value is fixed and unique in this code base (the ASCII of "sigresp").
const lockKey int64 = 0x0073_6967_7265_7370

// DB is what the engine runs on: a pool.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Ingester ingests the resource.user_restricted signals
// (*securitysignal.Ingester).
type Ingester interface {
	Ingest(ctx context.Context, tx pgx.Tx, in securitysignal.Input) (securitysignal.Row, error)
}

// RuleSource is the rule set: the evaluator (*rules.Evaluator), whose
// listing carries each rule's effective threshold and notify-only flag.
type RuleSource interface {
	Rules() []rules.Listing
}

// Config builds an Engine.
type Config struct {
	DB DB
	// Ingester ingests the start and end signals; nil writes none.
	Ingester Ingester
	// Audit appends the start and end audit events; nil writes none.
	Audit securityaudit.Appender
	// Rules is the evaluator; nil evaluates no derived signal (a manual
	// response still works).
	Rules RuleSource
	// Now is the clock (tests set it).
	Now      func() time.Time
	Interval time.Duration
	Logger   *slog.Logger
	Metrics  *Metrics
}

// Engine starts, sweeps and ends the responses.
type Engine struct {
	db       DB
	ingester Ingester
	audit    securityaudit.Appender
	rules    RuleSource
	now      func() time.Time
	interval time.Duration
	logger   *slog.Logger
	metrics  *Metrics
}

// ErrNoDB refuses an engine with no database.
var ErrNoDB = errors.New("security signal response engine needs a database")

// New builds the engine.
func New(cfg Config) (*Engine, error) {
	if cfg.DB == nil {
		return nil, ErrNoDB
	}
	e := &Engine{db: cfg.DB, ingester: cfg.Ingester, audit: cfg.Audit, rules: cfg.Rules, now: cfg.Now,
		interval: cfg.Interval, logger: cfg.Logger, metrics: cfg.Metrics}
	if e.now == nil {
		e.now = time.Now
	}
	if e.interval <= 0 {
		e.interval = Interval
	}
	if e.logger == nil {
		e.logger = slog.Default()
	}
	if e.metrics == nil {
		e.metrics = NewMetrics(nil)
	}
	return e, nil
}

// Result is what one pass did.
type Result struct {
	// Skipped is true when another replica held the lock.
	Skipped   bool
	Evaluated int
	Started   int
	Ended     int
	// EndFailures are ends that failed and are retried by the next pass.
	EndFailures int
	// Overdue are the active responses past their expiry after the sweep.
	Overdue int64
}

// Run runs a pass every interval until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		if _, err := e.RunOnce(ctx); err != nil && ctx.Err() == nil {
			e.logger.ErrorContext(ctx, "security signal response pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce runs one pass: the evaluation of the new derived signals, then
// the sweep. The sweep runs when the evaluation fails, so one row the
// evaluation cannot get past never keeps a throttle on.
func (e *Engine) RunOnce(ctx context.Context) (Result, error) {
	res, evalErr := e.evaluate(ctx)
	if res.Skipped {
		return res, nil
	}
	swept, sweepErr := e.Sweep(ctx)
	res.Ended += swept.Ended
	res.EndFailures += swept.EndFailures
	res.Overdue = swept.Overdue
	return res, errors.Join(evalErr, sweepErr)
}

var (
	tryLockSQL    = `SELECT pg_try_advisory_xact_lock($1)`
	readCursorSQL = `
SELECT recorded_at FROM elitea_runtime.security_signal_response_cursor WHERE id = 1 FOR UPDATE`
	seedCursorSQL = `
INSERT INTO elitea_runtime.security_signal_response_cursor (id, recorded_at)
VALUES (1, clock_timestamp()) ON CONFLICT (id) DO NOTHING`
	moveCursorSQL = `
UPDATE elitea_runtime.security_signal_response_cursor SET recorded_at = greatest(recorded_at, $1) WHERE id = 1`
	// The committed derived rows from the cursor minus the overlap that no
	// pass evaluated yet.
	derivedPageSQL = `
SELECT s.event_id::text, s.signal_type, ` + securitysignal.RowProjectSQL("s") + `, s.recorded_at, s.canonical
  FROM elitea_runtime.security_signals AS s
 WHERE s.recorded_at >= $1::timestamptz
   AND s.category = 'derived'
   AND s.signal_type <> 'chain.epoch_link'
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_response_evaluations AS v
                    WHERE v.derived_event_id = s.event_id)
 ORDER BY s.recorded_at, s.id
 LIMIT $2`
	recordEvaluationSQL = `
INSERT INTO elitea_runtime.security_signal_response_evaluations
    (derived_event_id, rule_id, outcome, started_kinds, evaluated_at)
VALUES ($1::text::uuid, $2, $3, $4, $5)
ON CONFLICT (derived_event_id) DO NOTHING`
	pruneEvaluationsSQL = `
DELETE FROM elitea_runtime.security_signal_response_evaluations WHERE evaluated_at < $1`
	// The fire that wrote a derived signal: how many of its members were
	// server-origin and the threshold it was made at (shared 0379).
	fireSQL = `
SELECT server_member_count, threshold FROM elitea_runtime.security_signal_rule_fires
 WHERE derived_event_id = $1::text::uuid`
	bindingSQL = `
SELECT responses FROM elitea_runtime.security_signal_rules WHERE rule_id = $1 AND enabled`
)

// derivedRow is one derived ledger row a pass read.
type derivedRow struct {
	eventID    string
	ruleID     string
	projectID  objectids.ProjectID
	recordedAt time.Time
	canonical  securitysignal.Canonical
	decodeErr  error
}

// evaluate runs the evaluation in one transaction: the lock, the cursor,
// one page of derived rows, their starts and their evaluation rows.
func (e *Engine) evaluate(ctx context.Context) (Result, error) {
	var (
		res      Result
		outcomes []string
		starts   []Response
	)
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		var locked bool
		if err := tx.QueryRow(ctx, tryLockSQL, lockKey).Scan(&locked); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if !locked {
			res.Skipped = true
			return nil
		}
		cursor, err := readCursor(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := readDerived(ctx, tx, cursor.Add(-Overlap))
		if err != nil {
			return err
		}
		now := e.now().UTC()
		for _, row := range rows {
			outcome, started := e.evaluateIsolated(ctx, tx, row, now)
			kinds := make([]string, 0, len(started))
			for _, r := range started {
				kinds = append(kinds, r.Kind)
			}
			if _, err := tx.Exec(ctx, recordEvaluationSQL, row.eventID, row.ruleID, outcome, kinds, now); err != nil {
				return fmt.Errorf("record the evaluation: %w", err)
			}
			res.Evaluated++
			res.Started += len(started)
			outcomes = append(outcomes, outcome)
			starts = append(starts, started...)
		}
		if len(rows) > 0 {
			if _, err := tx.Exec(ctx, moveCursorSQL, rows[len(rows)-1].recordedAt); err != nil {
				return fmt.Errorf("move the cursor: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, pruneEvaluationsSQL, now.Add(-evaluationRetention)); err != nil {
			return fmt.Errorf("prune the evaluations: %w", err)
		}
		return nil
	})
	if err != nil {
		return Result{}, fmt.Errorf("security signal response evaluation: %w", err)
	}
	// Counted once committed: a pass that rolls back is repeated by the
	// next, and its work is counted then.
	for _, outcome := range outcomes {
		e.metrics.evaluated(ctx, outcome)
	}
	for _, r := range starts {
		e.metrics.started(ctx, r.Kind, r.Cause)
	}
	return res, nil
}

// evaluateIsolated evaluates one derived row under a savepoint. A row whose
// evaluation fails is rolled back alone and recorded as failed, so it never
// holds back the derived signals after it.
func (e *Engine) evaluateIsolated(ctx context.Context, tx pgx.Tx, row derivedRow, now time.Time) (string, []Response) {
	var (
		outcome string
		started []Response
	)
	err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		var err error
		outcome, started, err = e.evaluateOne(ctx, savepoint, row, now)
		return err
	})
	if err != nil {
		e.logger.ErrorContext(ctx, "security signal response evaluation failed", "rule", row.ruleID,
			"event_id", row.eventID, "err", err)
		return OutcomeFailed, nil
	}
	return outcome, started
}

func readCursor(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, readCursorSQL).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, seedCursorSQL); err != nil {
			return time.Time{}, fmt.Errorf("seed the cursor: %w", err)
		}
		err = tx.QueryRow(ctx, readCursorSQL).Scan(&at)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the cursor: %w", err)
	}
	return at, nil
}

func readDerived(ctx context.Context, tx pgx.Tx, from time.Time) ([]derivedRow, error) {
	rows, err := tx.Query(ctx, derivedPageSQL, from, batch)
	if err != nil {
		return nil, fmt.Errorf("read the derived signals: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (derivedRow, error) {
		var (
			d    derivedRow
			body []byte
		)
		if err := row.Scan(&d.eventID, &d.ruleID, &d.projectID, &d.recordedAt, &body); err != nil {
			return d, err
		}
		d.decodeErr = json.Unmarshal(body, &d.canonical)
		return d, nil
	})
}

// evaluateOne decides one derived signal and starts its bound kinds. It
// answers the outcome and the responses it started.
func (e *Engine) evaluateOne(ctx context.Context, tx pgx.Tx, row derivedRow, now time.Time) (string, []Response, error) {
	bindings, err := readBindings(ctx, tx, row.ruleID)
	if err != nil {
		return "", nil, err
	}
	if len(bindings) == 0 {
		return OutcomeNoBinding, nil, nil
	}
	if row.decodeErr != nil {
		return OutcomeUnverifiable, nil, nil
	}
	fired, err := time.Parse(time.RFC3339Nano, row.canonical.Time)
	if err != nil {
		return OutcomeUnverifiable, nil, nil
	}
	if now.Sub(fired) > StaleAfter {
		return OutcomeStale, nil, nil
	}
	sig := row.canonical.Signal
	if slices.Contains(sig.Labels, rules.NotifyOnlyLabel) {
		return OutcomeNotifyOnly, nil, nil
	}
	rule, known := e.listing(row.ruleID)
	if !known {
		return OutcomeUnverifiable, nil, nil
	}
	if rule.NotifyOnly {
		return OutcomeNotifyOnly, nil, nil
	}
	actor := row.canonical.Actor
	if actor.Role == "affected" {
		return OutcomeAffected, nil, nil
	}
	if (actor.Type != "user" && actor.Type != "principal") || actor.ID == "" {
		return OutcomeNoSubject, nil, nil
	}
	server, threshold, known, err := fireCounts(ctx, tx, row.eventID)
	if err != nil {
		return "", nil, err
	}
	if !known {
		return OutcomeUnverifiable, nil, nil
	}
	if server < threshold {
		return OutcomeClientOrigin, nil, nil
	}
	userID, err := securitysignal.Resolve(ctx, tx, actor.ID, securitysignal.PurposeExport)
	if errors.Is(err, securitysignal.ErrSubjectNotFound) {
		return OutcomeNoSubject, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var started []Response
	active := false
	for _, kind := range bindings.Kinds() {
		r, ok, err := e.startIn(ctx, tx, start{
			kind: kind, userID: userID, cause: CauseRule, ruleID: row.ruleID, causeEventID: row.eventID,
			causeProjectID: row.projectID, binding: bindings[kind], at: now,
		})
		switch {
		case errors.Is(err, ErrNoSubject) || errors.Is(err, ErrUnavailable):
			e.logger.WarnContext(ctx, "security signal response not started", "rule", row.ruleID,
				"event_id", row.eventID, "kind", kind, "err", err)
			continue
		case err != nil:
			return "", nil, err
		case !ok:
			active = true
			continue
		}
		started = append(started, r)
	}
	switch {
	case len(started) > 0:
		return OutcomeStarted, started, nil
	case active:
		return OutcomeAlreadyActive, started, nil
	}
	return OutcomeFailed, started, nil
}

// readBindings reads the rule's bindings from the rules table, in the
// pass's transaction (never a cache: a binding just removed starts
// nothing).
func readBindings(ctx context.Context, tx pgx.Tx, ruleID string) (rules.Responses, error) {
	var raw []byte
	err := tx.QueryRow(ctx, bindingSQL, ruleID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the rule's responses: %w", err)
	}
	return rules.DecodeResponses(raw), nil
}

// listing is the rule's entry in the evaluator's listing.
func (e *Engine) listing(ruleID string) (rules.Listing, bool) {
	if e.rules == nil {
		return rules.Listing{}, false
	}
	for _, l := range e.rules.Rules() {
		if l.ID == ruleID {
			return l, true
		}
	}
	return rules.Listing{}, false
}

// fireCounts reads the recount of a derived signal's fire: the members
// whose signals all had origin server, and the threshold the fire was made
// at. known is false for a derived signal with no fire row (pruned, or a
// fire from before shared 0379): it starts nothing.
func fireCounts(ctx context.Context, tx pgx.Tx, derivedEventID string) (server, threshold int, known bool, err error) {
	var s, t *int
	err = tx.QueryRow(ctx, fireSQL, derivedEventID).Scan(&s, &t)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("read the fire: %w", err)
	}
	if s == nil || t == nil || *t < 1 {
		return 0, 0, false, nil
	}
	return *s, *t, true, nil
}

// startIn starts one response in tx with its signal and audit event.
func (e *Engine) startIn(ctx context.Context, tx pgx.Tx, s start) (Response, bool, error) {
	r, ok, err := insert(ctx, tx, s)
	if err != nil || !ok {
		return r, ok, err
	}
	if err := e.record(ctx, tx, r, securitysignal.RestrictionStarted, s.operatorID, r.StartedAt); err != nil {
		return Response{}, false, err
	}
	return r, true, nil
}

// record writes the change's audit event (in tx: an audit that cannot be
// written fails the change) and its signal (under a savepoint: a signal
// never fails the change).
func (e *Engine) record(ctx context.Context, tx pgx.Tx, r Response, phase string, operatorID objectids.UserID, at time.Time) error {
	if e.audit != nil {
		if err := e.audit.Append(ctx, tx, auditEvent(r, phase, operatorID, at)); err != nil {
			return fmt.Errorf("append the audit event: %w", err)
		}
	}
	if e.ingester == nil {
		return nil
	}
	in, ok := securitysignal.DeriveUserRestrictedSignal(securitysignal.UserRestriction{
		ResponseID: r.ID, Phase: phase, Kind: r.Kind, Cause: r.Cause, EndedBy: r.EndedBy, UserID: r.TargetUserID,
		ProjectID: r.CauseProjectID, CauseEventID: r.CauseEventID, At: at,
	})
	if !ok {
		return nil
	}
	if err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		_, err := e.ingester.Ingest(ctx, savepoint, in)
		return err
	}); err != nil {
		e.metrics.signalDropped(ctx)
		e.logger.WarnContext(ctx, "security signal response signal dropped", "response_id", r.ID, "phase", phase, "err", err)
	}
	return nil
}

// The audit actions.
const (
	AuditActionStarted = "user.restriction.started"
	AuditActionEnded   = "user.restriction.ended"
)

// auditEvent is the ai.elitea.security.v1.user.restriction event of one
// change: reason codes only, never the operator's note.
func auditEvent(r Response, phase string, operatorID objectids.UserID, at time.Time) securityaudit.SecurityEvent {
	action := AuditActionStarted
	if phase == securitysignal.RestrictionEnded {
		action = AuditActionEnded
	}
	reasons := []string{"kind:" + r.Kind, "cause:" + r.Cause, "response:" + r.ID.String()}
	if r.RuleID != "" {
		reasons = append(reasons, "rule:"+r.RuleID)
	}
	if r.Kind == KindThrottleUser {
		reasons = append(reasons, "requests_per_min:"+strconv.FormatInt(r.RequestsPerMin, 10))
	}
	if phase == securitysignal.RestrictionEnded {
		reasons = append(reasons, "ended_by:"+r.EndedBy)
	} else {
		reasons = append(reasons, "expires_at:"+strconv.FormatInt(r.ExpiresAt.Unix(), 10))
	}
	principal := "system:security_signal_responses"
	if operatorID.Valid() {
		principal = userref.Ref(operatorID)
	}
	e := securityaudit.SecurityEvent{
		ID:   uuid.NewSHA1(auditNamespace, []byte(r.ID.String()+"\x00"+phase)).String(),
		Type: securityaudit.TypeUserRestriction, Time: at.UTC(),
		Action: action, Effect: securityaudit.EffectAllow, Reasons: reasons, PrincipalRef: principal,
		ResourceType: "user", ResourceID: r.TargetUserID.String(),
	}
	if !r.TargetUserID.Valid() {
		e.ResourceID = ""
	}
	return e.InProject(uuid.UUID(r.CauseProjectID))
}

var auditNamespace = uuid.MustParse("9d2c4e71-3b8a-5f06-a1d7-4e6c2b9f8a15")

// Sweep ends every active response past its expiry, and every rule
// response whose rule no longer binds the kind, each in its own
// transaction under the engine's lock. A failed end is counted on the row
// and retried by the next sweep.
func (e *Engine) Sweep(ctx context.Context) (Result, error) {
	var res Result
	now := e.now().UTC()
	due, err := e.dueResponses(ctx, now)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, d := range due {
		ended, skipped, err := e.endDue(ctx, d, now)
		switch {
		case skipped:
			res.Skipped = true
		case err != nil:
			res.EndFailures++
			e.metrics.endFailed(ctx)
			errs = append(errs, err)
			e.countFailure(ctx, d.id)
		case ended:
			res.Ended++
		}
	}
	overdue, err := e.overdue(ctx, now)
	if err != nil {
		errs = append(errs, err)
	}
	res.Overdue = overdue
	e.metrics.recordOverdue(ctx, overdue)
	return res, errors.Join(errs...)
}

type due struct {
	id      objectids.ObjectID
	endedBy string
}

// dueSQL: the expired active responses, and the active rule responses
// whose rule's binding no longer names the kind (or whose rule is off).
const dueSQL = `
SELECT r.id, CASE WHEN r.expires_at <= $1 THEN 'expiry' ELSE 'rule' END
  FROM elitea_runtime.security_signal_responses AS r
  LEFT JOIN elitea_runtime.security_signal_rules AS k ON k.rule_id = r.rule_id
 WHERE r.ended_at IS NULL
   AND (r.expires_at <= $1
        OR (r.cause = 'rule' AND (k.rule_id IS NULL OR NOT k.enabled OR NOT (k.responses ? r.kind))))
 ORDER BY r.expires_at, r.seq
 LIMIT $2`

const overdueSQL = `
SELECT count(*) FROM elitea_runtime.security_signal_responses WHERE ended_at IS NULL AND expires_at <= $1`

func (e *Engine) dueResponses(ctx context.Context, now time.Time) ([]due, error) {
	var out []due
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, dueSQL, now, sweepBatch)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (due, error) {
			var d due
			return d, row.Scan(&d.id, &d.endedBy)
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("security signal response sweep: read the due responses: %w", err)
	}
	return out, nil
}

// endDue ends one due response under the lock. ended is false when it was
// no longer due (ended meanwhile).
func (e *Engine) endDue(ctx context.Context, d due, now time.Time) (ended, skipped bool, err error) {
	var kind string
	err = pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		var locked bool
		if err := tx.QueryRow(ctx, tryLockSQL, lockKey).Scan(&locked); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if !locked {
			skipped = true
			return nil
		}
		r, err := scanResponse(tx.QueryRow(ctx, lockResponseSQL, d.id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock the response: %w", err)
		}
		if !r.Active() {
			return nil
		}
		at := now
		if d.endedBy == EndedByExpiry || !r.ExpiresAt.After(now) {
			// An expiry ends at the expires_at, whenever the sweep ran.
			d.endedBy, at = EndedByExpiry, r.ExpiresAt
		}
		if err := end(ctx, tx, &r, d.endedBy, objectids.UserID{}, at); err != nil {
			return err
		}
		if err := e.record(ctx, tx, r, securitysignal.RestrictionEnded, objectids.UserID{}, at); err != nil {
			return err
		}
		kind, ended = r.Kind, true
		return nil
	})
	if err != nil {
		return false, false, fmt.Errorf("security signal response sweep: end response %s: %w", d.id, err)
	}
	if ended {
		e.metrics.endedOne(ctx, kind, d.endedBy)
	}
	return ended, skipped, nil
}

func (e *Engine) countFailure(ctx context.Context, id objectids.ObjectID) {
	if err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, countEndFailureSQL, id)
		return err
	}); err != nil {
		e.logger.WarnContext(ctx, "security signal response: could not count the failed end", "response_id", id, "err", err)
	}
}

func (e *Engine) overdue(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, overdueSQL, now).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("security signal response sweep: count the overdue responses: %w", err)
	}
	return n, nil
}

// reviewedSQL reads the signal an operator acts on.
var reviewedSQL = `
SELECT s.event_id::text, ` + securitysignal.RowProjectSQL("s") + `, s.canonical FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = $1::uuid AND s.signal_type <> 'chain.epoch_link'`

// StartManual starts an operator's response from a signal: the same guards
// as a rule's (the person is the signal's actor as subject, never
// affected, and resolves), the same bounds and expiry. The threshold guard
// is the rule engine's; an operator's decision is the evidence here.
func (e *Engine) StartManual(ctx context.Context, m ManualStart) (Response, error) {
	if !slices.Contains(rules.ResponseKinds, m.Kind) || !m.OperatorID.Valid() {
		return Response{}, ErrInvalid
	}
	if err := rules.CheckResponses(rules.Rule{ID: "derived.manual"}, rules.Responses{m.Kind: m.Binding}); err != nil {
		return Response{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var r Response
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		var (
			eventID   string
			projectID objectids.ProjectID
			body      []byte
		)
		err := tx.QueryRow(ctx, reviewedSQL, m.SignalEventID).Scan(&eventID, &projectID, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSignalNotFound
		}
		if err != nil {
			return fmt.Errorf("read the signal: %w", err)
		}
		var canonical securitysignal.Canonical
		if err := json.Unmarshal(body, &canonical); err != nil {
			return ErrNoSubject
		}
		userID, err := subjectOf(ctx, tx, canonical)
		if err != nil {
			return err
		}
		started, ok, err := e.startIn(ctx, tx, start{
			kind: m.Kind, userID: userID, cause: CauseManual, causeEventID: eventID, causeProjectID: projectID,
			binding: m.Binding, operatorID: m.OperatorID, at: e.now(),
		})
		if err != nil {
			return err
		}
		if !ok {
			existing, err := scanResponse(tx.QueryRow(ctx, sameManualSQL, m.Kind, userID, eventID, m.OperatorID))
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAlreadyActive
			}
			if err != nil {
				return fmt.Errorf("read the active response: %w", err)
			}
			return &AlreadyStartedError{Existing: existing}
		}
		r = started
		return nil
	})
	if err != nil {
		return Response{}, err
	}
	return r, nil
}

// subjectOf is the person a signal names as its subject: the actor, or a
// person target the actor is not (a membership's account). ErrAffected for
// a person named as affected.
func subjectOf(ctx context.Context, tx pgx.Tx, c securitysignal.Canonical) (objectids.UserID, error) {
	surrogate := ""
	switch {
	case (c.Actor.Type == "user" || c.Actor.Type == "principal") && c.Actor.ID != "":
		if c.Actor.Role == "affected" {
			return objectids.UserID{}, ErrAffected
		}
		surrogate = c.Actor.ID
	case c.Target != nil && c.Target.Type == "user" && c.Target.ID != "":
		surrogate = c.Target.ID
	default:
		return objectids.UserID{}, ErrNoSubject
	}
	userID, err := securitysignal.Resolve(ctx, tx, surrogate, securitysignal.PurposeExport)
	if errors.Is(err, securitysignal.ErrSubjectNotFound) {
		return objectids.UserID{}, ErrNoSubject
	}
	return userID, err
}

// End ends an active response early (POST
// /api/v2/console/security_signal_responses/{id}:end). An early end happens
// once: a second is ErrEnded.
func (e *Engine) End(ctx context.Context, id objectids.ObjectID, operatorID objectids.UserID) (Response, error) {
	var r Response
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		var err error
		r, err = scanResponse(tx.QueryRow(ctx, lockResponseSQL, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the response: %w", err)
		}
		if !r.Active() {
			return ErrEnded
		}
		now := e.now().UTC()
		endedBy := EndedByOperator
		at := now
		if !r.ExpiresAt.After(now) {
			// It expired before the operator came: the sweep's end.
			endedBy, at = EndedByExpiry, r.ExpiresAt
		}
		if err := end(ctx, tx, &r, endedBy, operatorID, at); err != nil {
			return err
		}
		if err := e.record(ctx, tx, r, securitysignal.RestrictionEnded, operatorID, at); err != nil {
			return err
		}
		if r.TargetUserID.Valid() {
			if err := tx.QueryRow(ctx, subjectSQL, r.TargetUserID).Scan(&r.TargetSubject); err != nil {
				return fmt.Errorf("read the subject: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Response{}, err
	}
	e.metrics.endedOne(ctx, r.Kind, r.EndedBy)
	return r, nil
}
