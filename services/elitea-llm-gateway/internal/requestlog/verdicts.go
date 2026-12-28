package requestlog

// The guardrail verdict sink (ADR-0043 decision 1, shared migration 0214).
//
// A guardrail verdict is a step record of the run (ADR-0042) when the request
// carries an execution id. The gateway does not write elitea_runtime.run_steps:
// that table is a hash chain elitea-main owns, and the gateway has no internal
// channel to elitea-main. So the gateway writes its verdicts to its own table,
// gateway.guardrail_verdicts, keyed by execution_id, and elitea-main joins the
// table into the run's step evidence when it reads a run (runevidence). A
// request without an execution id still gets its verdict rows, with a NULL
// execution_id, next to its request log row.
//
// The verdicts ride the request log's batch: no second writer. They are
// written after the request log rows, and their failure does not fail the
// request log batch: the Recorder counts the request log rows as written.
// When the request log rows are refused, their verdicts are held (below). They follow the request log's retention window (the
// `gateway_request_log` retention class).
//
// # The write is a backstop and is made reliable (ADR-0058 section 4, E1.1)
//
// The verdict rows are the table backstop the signal reconcile routine
// (E1.9a, #2350) reads, so a failed insert does not drop them. It is tried
// again after each of verdictRetryDelays, inside the same batch; what is still
// unwritten is held in a bounded in-memory queue (maxPendingVerdicts rows),
// and the next WriteBatch writes the queue first. Only an overflow of that
// queue drops rows: the OLDEST are dropped, each one is added to
// gateway_guardrail_verdict_write_failures_total, and one log line with counts
// opens and one closes each drop episode. That bound is the decision of
// #2342 and is reversible (a constant). While a hold is open the next batches
// make one attempt each, without the in-batch waits, so a database that keeps
// failing does not stall the single request-log writer.
//
// Errors are sorted (classifyVerdictError). A server answer rolled the
// statement back: a refusal that can pass is retried and held; a refusal that
// cannot (SQLSTATE class 22, 23, 42) is narrowed to the refused rows by
// halving, which are dropped and counted, so one bad row never blocks the
// queue. An error before anything was sent is retried and held. Any other
// error is an unknown outcome: the INSERT may have committed. It is retried
// too, which can leave a duplicate row with the same event_id; that is the
// owner's decision of #2342 (a duplicate over a lost verdict, reversible),
// counted in gateway_guardrail_verdict_unknown_outcome_retries_total. The
// tables have no unique index (the ADR forbids indexes on them), so readers
// count distinct event_id (elitea-main repos, the reconcile routine).
//
// A database without the table (42P01, shared 0214 not applied) latches
// verdictsUntil and holds the verdicts without an in-batch retry; its queue
// overflow is not counted (that database has no place for verdicts). A database
// without the event id columns (42703, the ADR-0058 E1.1 migration not
// applied) latches verdictEventIDUntil, and the same rows are written at once
// with the older column list, without their ids. Rows written that way have a
// NULL event_id, and the reconcile routine skips NULL ids.
//
// The crash window is accepted by the ADR: a replica killed without a
// shutdown loses its queue uncounted. A clean shutdown counts what it could
// not write (DropPendingVerdicts).

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

const verdictInsertColumnsUpTo0247 = `(occurred_at, project_id, user_id, execution_id, route, stage, row_name,
	detector, detector_type, action, outcome, fail_mode, labels, findings, max_score, latency_ms, runs`

// verdictInsertColumns is the full list with the ADR-0058 E1.1 ids, and
// legacyVerdictInsertColumns the list a database without them takes.
const (
	verdictInsertColumns       = verdictInsertColumnsUpTo0247 + `, event_id, request_event_id)`
	legacyVerdictInsertColumns = verdictInsertColumnsUpTo0247 + `)`
)

// The bind counts of the two lists.
const (
	verdictColumnsPerRow       = 19
	legacyVerdictColumnsPerRow = 17
)

// maxVerdictsPerBatch bounds one INSERT: 19 columns × 3000 rows stays far
// below the 65535 bind parameters Postgres accepts.
const maxVerdictsPerBatch = 3000

// maxPendingVerdicts bounds the verdict rows held for the next batch after a
// failed write: four full INSERTs. An overflow drops the oldest rows, counted.
const maxPendingVerdicts = 4 * maxVerdictsPerBatch

// verdictRetryDelays are the waits before the in-batch retries of a failed
// verdict write. Their sum bounds what a failing database adds to one flush.
var verdictRetryDelays = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond}

// MetricGuardrailVerdictWriteFailures counts the guardrail verdicts that were
// dropped unwritten: an overflow of the held queue, or the queue left at a
// clean shutdown. A failed INSERT alone drops nothing (it is retried and
// held). The request log rows of the same batch are written.
const MetricGuardrailVerdictWriteFailures = "gateway_guardrail_verdict_write_failures_total"

var verdictWriteFailures = expvar.NewInt(MetricGuardrailVerdictWriteFailures)

// VerdictWriteFailures returns the number of verdicts dropped unwritten, since
// the process started.
func VerdictWriteFailures() int64 { return verdictWriteFailures.Value() }

// verdictRow is one verdict with the request-log facts its row repeats.
type verdictRow struct {
	occurredAt  time.Time
	projectID   string
	userID      string
	executionID string
	route       string
	verdict     guardrail.Verdict
}

// verdictRowsOf flattens the verdicts of a batch, in order.
func verdictRowsOf(records []Record) []verdictRow {
	var rows []verdictRow
	for _, record := range records {
		for _, v := range record.Guardrails {
			rows = append(rows, verdictRow{
				occurredAt:  record.OccurredAt,
				projectID:   record.ProjectID,
				userID:      record.UserID,
				executionID: record.ExecutionID,
				route:       record.Route,
				verdict:     v,
			})
		}
	}
	return rows
}

// sleepContext waits for d or until ctx ends.
func sleepContext(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// MetricGuardrailVerdictUnknownOutcome counts the verdict INSERTs whose
// outcome the gateway could not know (the connection failed after the
// statement was sent) and that were written again. Such a retry can leave a
// duplicate row with the same event_id (a decision of #2342, reversible): a
// duplicate is preferred to a lost backstop row, and every reader that joins
// on event_id sees one fact.
const MetricGuardrailVerdictUnknownOutcome = "gateway_guardrail_verdict_unknown_outcome_retries_total"

var verdictUnknownOutcome = expvar.NewInt(MetricGuardrailVerdictUnknownOutcome)

// verdictErrorClass is what a failed verdict INSERT says about its rows.
type verdictErrorClass int

const (
	// verdictErrorTransient: the server refused the statement (it was rolled
	// back) for a reason that can pass, or nothing reached the server. A
	// retry cannot duplicate a row.
	verdictErrorTransient verdictErrorClass = iota
	// verdictErrorPermanent: the server refused a row it will always refuse
	// (a data, integrity or statement error). A retry would block every
	// later verdict behind it, so the refused rows are isolated and dropped.
	verdictErrorPermanent
	// verdictErrorUnknown: the statement may have committed (the connection
	// failed after it was sent, or the deadline hit while it ran). A retry
	// may write a duplicate with the same event_id; it is retried anyway and
	// counted in MetricGuardrailVerdictUnknownOutcome.
	verdictErrorUnknown
)

// classifyVerdictError sorts an INSERT error. A PgError is an answer from
// the server, so the single-statement transaction was rolled back; its
// SQLSTATE class decides transient or permanent (a missing table, 42P01, and
// a missing id column, 42703, are handled before and stay transient here).
// An error pgconn marks safe to retry happened before anything was sent.
// Everything else is an unknown outcome.
func classifyVerdictError(err error) verdictErrorClass {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code == "42P01" || isMissingVerdictIDColumn(err) {
			return verdictErrorTransient
		}
		switch pgErr.Code[:min(2, len(pgErr.Code))] {
		case "22", "23", "42":
			return verdictErrorPermanent
		}
		return verdictErrorTransient
	}
	if pgconn.SafeToRetry(err) {
		return verdictErrorTransient
	}
	return verdictErrorUnknown
}

// writeVerdictsAfterLog writes the held verdicts and then those of a batch
// whose request log rows are already committed. What a failed write leaves is
// held for the next batch (holdVerdicts). It never fails the batch.
func (s *Store) writeVerdictsAfterLog(ctx context.Context, records []Record) {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	rows := append(s.pendingVerdicts, verdictRowsOf(records)...)
	s.pendingVerdicts = nil
	if len(rows) == 0 {
		return
	}
	left, err := s.writeVerdictsRetrying(ctx, rows)
	if err == nil {
		s.verdictsRecovered()
		return
	}
	s.holdVerdicts(left, err)
}

// holdVerdictsOfFailedBatch keeps the verdicts of a batch whose request log
// rows were refused: the Recorder discards those rows (its rule), but a
// verdict row does not need its request-log row to be a backstop, so the
// verdicts wait for the next batch like any other held verdict.
func (s *Store) holdVerdictsOfFailedBatch(records []Record, cause error) {
	fresh := verdictRowsOf(records)
	if len(fresh) == 0 {
		return
	}
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	s.holdVerdicts(append(s.pendingVerdicts, fresh...), cause)
}

// writeVerdictsRetrying writes rows, retrying after each verdictRetryDelays
// entry. It returns the rows still unwritten and the last error. A missing
// table (42P01) is not retried inside the batch: it is latched. While an
// outage is already open (the previous write failed too), the batch makes one
// attempt and no in-batch retry, so a database that keeps failing costs the
// request-log writer one statement per flush, not the backoff every time.
// Caller holds verdictMu.
func (s *Store) writeVerdictsRetrying(ctx context.Context, rows []verdictRow) ([]verdictRow, error) {
	retries := len(verdictRetryDelays)
	if s.verdictOutage {
		retries = 0
	}
	for attempt := 0; ; attempt++ {
		if s.latched(&s.verdictsUntil) {
			return rows, errVerdictTableMissing
		}
		written, err := s.writeVerdicts(ctx, rows)
		rows = rows[written:]
		if err == nil {
			return nil, nil
		}
		if isUndefinedTable(err) {
			s.verdictsUntil.Store(s.now().Add(legacyColumnsRetry).UnixNano())
			return rows, err
		}
		if attempt >= retries || ctx.Err() != nil {
			return rows, err
		}
		s.sleep(ctx, verdictRetryDelays[attempt])
	}
}

// errVerdictTableMissing is the hold reason while the missing-table latch is set.
var errVerdictTableMissing = errors.New("gateway.guardrail_verdicts is missing (shared 0214 not applied); the verdicts are held")

// holdVerdicts keeps rows for the next batch, at most maxPendingVerdicts. An
// overflow drops the oldest rows and counts them, except while the table is
// missing (shared 0214 not applied): that database has no place for verdicts
// and the counter would only measure traffic, so the overflow is dropped
// quietly, as before #2342. One line opens a hold episode and one closes it
// (verdictsRecovered); a drop episode logs once at its start. Caller holds
// verdictMu.
func (s *Store) holdVerdicts(rows []verdictRow, cause error) {
	if over := len(rows) - maxPendingVerdicts; over > 0 {
		if !errors.Is(cause, errVerdictTableMissing) && !isUndefinedTable(cause) {
			verdictWriteFailures.Add(int64(over))
		}
		if s.dropEpisode == 0 {
			slog.Default().Error("requestlog: guardrail verdict queue is full; the oldest verdicts are dropped until a write succeeds",
				"dropped", over, "held", maxPendingVerdicts, "err", cause)
		}
		s.dropEpisode += int64(over)
		rows = rows[over:]
	}
	s.pendingVerdicts = append([]verdictRow(nil), rows...)
	if !s.verdictOutage {
		s.verdictOutage = true
		slog.Default().Warn("requestlog: guardrail verdict write failed; the verdicts are held for the next batch until a write succeeds",
			"held", len(s.pendingVerdicts), "err", cause)
	}
}

// verdictsRecovered closes a hold episode, and the drop episode in it, once
// the queue is written. Caller holds verdictMu.
func (s *Store) verdictsRecovered() {
	if !s.verdictOutage {
		return
	}
	slog.Default().Warn("requestlog: guardrail verdict writes recovered; the held verdicts are written",
		"dropped_in_episode", s.dropEpisode)
	s.verdictOutage = false
	s.dropEpisode = 0
}

// DropPendingVerdicts counts and forgets the verdicts still held, and returns
// their number. The Recorder calls it after its last flush at shutdown, so a
// queue that a stopping process cannot write is counted, not lost in silence.
func (s *Store) DropPendingVerdicts() int64 {
	if s == nil {
		return 0
	}
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	n := int64(len(s.pendingVerdicts))
	if n > 0 {
		verdictWriteFailures.Add(n)
		slog.Default().Error("requestlog: guardrail verdicts still held at shutdown are dropped",
			"dropped", n)
	}
	s.pendingVerdicts = nil
	return n
}

// isUndefinedTable reports Postgres 42P01, the code a missing table raises.
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// isMissingVerdictIDColumn reports a 42703 naming an ADR-0058 E1.1 column.
func isMissingVerdictIDColumn(err error) bool {
	return isMissingColumn(err, "event_id") || isMissingColumn(err, "request_event_id")
}

// writeVerdicts inserts rows in INSERTs of at most maxVerdictsPerBatch and
// returns how many rows it consumed (written, or dropped as permanently
// refused) before the first error that is worth a retry.
func (s *Store) writeVerdicts(ctx context.Context, rows []verdictRow) (int, error) {
	consumed := 0
	for consumed < len(rows) {
		end := min(consumed+maxVerdictsPerBatch, len(rows))
		chunk := rows[consumed:end]
		withIDs := !s.latched(&s.verdictEventIDUntil)
		err := s.insertVerdicts(ctx, chunk, withIDs)
		if err != nil && withIDs && isMissingVerdictIDColumn(err) {
			// A 42703 on the id columns: latch the older list and write the
			// same chunk again at once.
			s.verdictEventIDUntil.Store(s.now().Add(legacyColumnsRetry).UnixNano())
			withIDs = false
			err = s.insertVerdicts(ctx, chunk, false)
		}
		if err != nil {
			switch classifyVerdictError(err) {
			case verdictErrorPermanent:
				done, isolateErr := s.isolateRefused(ctx, chunk, withIDs)
				consumed += done
				if isolateErr != nil {
					return consumed, isolateErr
				}
				continue
			case verdictErrorUnknown:
				verdictUnknownOutcome.Add(1)
			}
			return consumed, err
		}
		consumed = end
	}
	return consumed, nil
}

// isolateRefused writes rows whose INSERT the server refused permanently,
// splitting them in halves until each refused row stands alone; a refused
// single row is dropped and counted in gateway_guardrail_verdict_write_failures_total.
// It returns how many rows from the front it consumed (written or dropped)
// and the first error worth a retry. One bad row costs about 2*log2(n)
// statements, and the rows around it are written.
func (s *Store) isolateRefused(ctx context.Context, rows []verdictRow, withIDs bool) (int, error) {
	if len(rows) == 1 {
		verdictWriteFailures.Add(1)
		slog.Default().Error("requestlog: the database refused a guardrail verdict row; it is dropped",
			"dropped", 1)
		return 1, nil
	}
	consumed := 0
	for _, half := range [][]verdictRow{rows[:len(rows)/2], rows[len(rows)/2:]} {
		err := s.insertVerdicts(ctx, half, withIDs)
		if err == nil {
			consumed += len(half)
			continue
		}
		switch classifyVerdictError(err) {
		case verdictErrorPermanent:
			done, isolateErr := s.isolateRefused(ctx, half, withIDs)
			consumed += done
			if isolateErr != nil {
				return consumed, isolateErr
			}
			continue
		case verdictErrorUnknown:
			verdictUnknownOutcome.Add(1)
		}
		return consumed, err
	}
	return consumed, nil
}

// insertVerdicts runs one INSERT of rows, with the id columns or without.
func (s *Store) insertVerdicts(ctx context.Context, rows []verdictRow, withIDs bool) error {
	columns, perRow := legacyVerdictInsertColumns, legacyVerdictColumnsPerRow
	if withIDs {
		columns, perRow = verdictInsertColumns, verdictColumnsPerRow
	}
	placeholders := make([]string, 0, len(rows))
	args := make([]any, 0, len(rows)*perRow)
	for index, row := range rows {
		placeholders = append(placeholders, rowPlaceholders(index*perRow, perRow))
		v := row.verdict
		labels := v.Labels
		if labels == nil {
			labels = []string{}
		}
		args = append(args,
			row.occurredAt,
			nullableProjectID(row.projectID),
			nullableUserID(row.userID),
			nullableExecutionID(row.executionID),
			truncate(row.route, 128),
			truncate(v.Stage, 16),
			truncate(v.Row, 255),
			truncate(v.Detector, 64),
			truncate(v.DetectorType, 32),
			truncate(v.Action, 16),
			truncate(v.Outcome, 16),
			truncate(v.FailMode, 8),
			labels,
			v.Findings,
			v.MaxScore,
			v.LatencyMS,
			v.Runs,
		)
		if withIDs {
			args = append(args, eventIDArg(v.EventID), eventIDArg(v.RequestEventID))
		}
	}
	statement := fmt.Sprintf(`INSERT INTO gateway.guardrail_verdicts %s VALUES %s`,
		columns, strings.Join(placeholders, ","))
	if _, err := s.db.Exec(ctx, statement, args...); err != nil {
		return fmt.Errorf("write guardrail verdicts: %w", err)
	}
	return nil
}

// pruneVerdicts deletes verdicts older than the request log window, in
// bounded batches (see pruneBatches). A request writes one verdict per
// detector, so this table grows several times faster than the request log.
func (s *Store) pruneVerdicts(ctx context.Context, olderThan time.Time) (int64, error) {
	if s.latched(&s.verdictsUntil) {
		return 0, nil
	}
	removed, err := s.pruneBatches(ctx, `
		DELETE FROM gateway.guardrail_verdicts
		 WHERE id IN (
		       SELECT id FROM gateway.guardrail_verdicts
		        WHERE occurred_at < $1
		        LIMIT $2)`, olderThan)
	if err != nil {
		if isUndefinedTable(err) {
			return removed, nil
		}
		return removed, fmt.Errorf("prune guardrail verdicts: %w", err)
	}
	return removed, nil
}
