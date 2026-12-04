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
// The verdicts ride the request log's batch: no second queue and no second
// writer. They are written after the request log rows, and their failure does
// not fail the request log batch: the Recorder counts the request log rows as
// written. They follow the request log's retention window (the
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
// #2342 and is reversible (a constant).
//
// A database without the table (42P01, shared 0214 not applied) latches
// verdictsUntil and holds the verdicts without an in-batch retry. A database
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

// writeVerdictsAfterLog writes the held verdicts and then those of a batch
// whose request log rows are already committed. What a failed write leaves is
// held for the next batch (holdVerdicts). It never fails the batch.
func (s *Store) writeVerdictsAfterLog(ctx context.Context, records []Record) {
	s.verdictMu.Lock()
	defer s.verdictMu.Unlock()
	rows := append(s.pendingVerdicts, verdictRowsOf(records)...)
	s.pendingVerdicts = nil
	if len(rows) == 0 {
		s.endDropEpisode()
		return
	}
	left, err := s.writeVerdictsRetrying(ctx, rows)
	if err == nil {
		s.endDropEpisode()
		return
	}
	s.holdVerdicts(left, err)
}

// writeVerdictsRetrying writes rows, retrying after each verdictRetryDelays
// entry. It returns the rows still unwritten and the last error. A missing
// table (42P01) is not retried inside the batch: it is latched.
func (s *Store) writeVerdictsRetrying(ctx context.Context, rows []verdictRow) ([]verdictRow, error) {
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
		if attempt >= len(verdictRetryDelays) || ctx.Err() != nil {
			return rows, err
		}
		s.sleep(ctx, verdictRetryDelays[attempt])
	}
}

// errVerdictTableMissing is the hold reason while the missing-table latch is set.
var errVerdictTableMissing = errors.New("gateway.guardrail_verdicts is missing (shared 0214 not applied); the verdicts are held")

// holdVerdicts keeps rows for the next batch, at most maxPendingVerdicts. An
// overflow drops the oldest rows and counts them. Caller holds verdictMu.
func (s *Store) holdVerdicts(rows []verdictRow, cause error) {
	if over := len(rows) - maxPendingVerdicts; over > 0 {
		verdictWriteFailures.Add(int64(over))
		if s.dropEpisode == 0 {
			slog.Default().Error("requestlog: guardrail verdict queue is full; the oldest verdicts are dropped until a write succeeds",
				"dropped", over, "held", maxPendingVerdicts, "err", cause)
		}
		s.dropEpisode += int64(over)
		rows = rows[over:]
	}
	s.pendingVerdicts = append([]verdictRow(nil), rows...)
	slog.Default().Warn("requestlog: guardrail verdict write failed; the verdicts are held for the next batch",
		"held", len(s.pendingVerdicts), "err", cause)
}

// endDropEpisode closes a drop episode with its total, once the queue is
// written. Caller holds verdictMu.
func (s *Store) endDropEpisode() {
	if s.dropEpisode == 0 {
		return
	}
	slog.Default().Warn("requestlog: guardrail verdict queue drained; the drop episode is over",
		"dropped", s.dropEpisode)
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
// returns how many rows were written before the first error. A 42703 on the
// id columns latches the older list and writes the same chunk again at once.
func (s *Store) writeVerdicts(ctx context.Context, rows []verdictRow) (int, error) {
	written := 0
	for written < len(rows) {
		end := min(written+maxVerdictsPerBatch, len(rows))
		chunk := rows[written:end]
		withIDs := !s.latched(&s.verdictEventIDUntil)
		err := s.insertVerdicts(ctx, chunk, withIDs)
		if err != nil && withIDs && isMissingVerdictIDColumn(err) {
			s.verdictEventIDUntil.Store(s.now().Add(legacyColumnsRetry).UnixNano())
			err = s.insertVerdicts(ctx, chunk, false)
		}
		if err != nil {
			return written, err
		}
		written = end
	}
	return written, nil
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
			nullableID(row.projectID),
			nullableID(row.userID),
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
