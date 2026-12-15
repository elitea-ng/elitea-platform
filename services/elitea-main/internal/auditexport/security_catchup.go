package auditexport

// The security_audit catch-up from the durable store (issue 3628, ADR-0058
// section 6 "Export sinks").
//
// The security_audit stream is delivered from the outbox: one pass reads a
// batch, fans it out to the sinks served at that moment and marks it
// exported. A sink that is not served (a project sink while
// security_signals.project_sinks_enabled is off, an administrator sink while
// main.auditExport.administratorSinks.enabled is off, a disabled record)
// keeps its positions, but the outbox never offers it those rows again.
//
// The durable store elitea_identity.security_audit_events holds every
// chained row, keyed by (partition_key, partition_seq), and is never deleted
// from. So:
//
//   - an outbox pass defers a sink whose position on a partition is below
//     the batch (behindSinks, errSinkBehind): it sends it nothing, takes no
//     lock of it, and the rows are marked exported as for every other sink.
//     A sink being caught up never holds the outbox;
//   - the relay's catch-up loop (securityaudit.Relay.CatchUp, its own
//     goroutine) delivers to each behind sink, under the sink lock, the
//     exported rows of its partitions above its positions, in chain order,
//     stamped from its delivery_seq counter, with its filter (and a project
//     sink's forced project) applied, a page at a time. A failing or slow
//     sink is logged and retried on the next tick; the other sinks go on;
//   - rows still pending in the outbox are never caught up: once the
//     sink's position reaches the outbox, the outbox delivers to it again.
//
// History older than a sink's position is never replayed: a new position
// starts after the partition's last row written before the sink started
// (securityCursorStartSQL, securitySinkStartSQL).

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const (
	// catchUpPageSize bounds the rows of one catch-up send.
	catchUpPageSize = 500
	// catchUpPagesPerPass bounds the pages one sink is sent per pass, so a
	// long catch-up shares the loop with the other behind sinks.
	catchUpPagesPerPass = 20
	// catchUpEnsureInterval is how often the catch-up gives the served
	// sinks positions on the partitions they have none on.
	catchUpEnsureInterval = 30 * time.Second
)

// ensureSinkPartitionsSQL gives the sinks ($1 names) a position on every
// partition written to since the sink started that they have none on
// (a project sink: its own project's only), starting at
// securityCursorStartSQL. Without it a sink that never had a position on a
// partition would miss the rows written there while it was not served
// until that partition is written to again. The positions are created
// through the owner function of shared 0391 (positionStartSQL, issue 3673).
var ensureSinkPartitionsSQL = `
WITH wanted AS MATERIALIZED (
    SELECT k.id AS sink_id, p.partition_key, ` + securityCursorStartSQL + ` AS start_id
      FROM elitea_runtime.audit_export_sinks k
      JOIN elitea_runtime.security_audit_heads p
        ON p.updated_at >= ` + securitySinkStartSQL + ` AND (k.origin <> 'project' OR p.partition_key = k.project_id::text)
     WHERE k.name = ANY($1::text[])
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors c
                        WHERE c.stream = 'security_audit' AND c.sink_id = k.id AND c.partition_key = p.partition_key)
)
SELECT 1 FROM wanted AS w
 WHERE ` + positionStartSQL("'security_audit'", "w.sink_id", "w.partition_key", "0", "w.start_id")

// behindSinksSQL names the sinks ($1 names) with a position the outbox will
// not move: the next row of the partition is stored and no longer pending.
const behindSinksSQL = `
SELECT DISTINCT k.name
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
  JOIN elitea_runtime.security_audit_heads h ON h.partition_key = c.partition_key
 WHERE c.stream = 'security_audit' AND k.name = ANY($1::text[]) AND ` + ownPartitionSQL + `
   AND c.last_id < h.last_seq
   AND EXISTS (SELECT 1 FROM elitea_identity.security_audit_events d
                WHERE d.partition_key = c.partition_key AND d.partition_seq = c.last_id + 1)
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_audit_outbox o
                    WHERE o.partition_key = c.partition_key AND o.partition_seq = c.last_id + 1
                      AND o.exported_at IS NULL)
 ORDER BY k.name`

// catchUpRowsSQL reads the durable rows above a sink's positions ($1
// partitions, $2 positions) that the outbox no longer offers, oldest first,
// at most $3. Within a partition the exported rows are a prefix (the outbox
// exports in seq order), so the rows of a partition read are contiguous from
// its position.
const catchUpRowsSQL = `
SELECT d.seq, d.partition_key, d.partition_seq, d.event_id::text, d.event_type, d.event::text,
       d.prev_hash, d.hash, d.created_at
  FROM unnest($1::text[], $2::bigint[]) AS k(p, last_id)
  JOIN elitea_runtime.security_audit_heads h ON h.partition_key = k.p AND h.last_seq > k.last_id
 CROSS JOIN LATERAL (
       SELECT e.seq, e.partition_key, e.partition_seq, e.event_id, e.event_type, e.event, e.prev_hash, e.hash, e.created_at
         FROM elitea_identity.security_audit_events e
        WHERE e.partition_key = k.p AND e.partition_seq > k.last_id
          AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_audit_outbox o
                           WHERE o.seq = e.seq AND o.exported_at IS NULL)
        ORDER BY e.partition_seq
        LIMIT $3) d
 ORDER BY d.seq
 LIMIT $3`

// catchUpState is the catch-up's memory across passes: when each sink was
// last given positions on its partitions (ensureSinkPartitionsSQL).
type catchUpState struct {
	mu      sync.Mutex
	ensured map[string]time.Time
}

// ensureDue answers the names whose partitions pass is due (a sink served
// for the first time on this replica is due at once). It claims nothing:
// ensured records the pass once it succeeded, so a failed pass is tried
// again on the next tick.
func (s *catchUpState) ensureDue(names []string, now time.Time) []string {
	if s == nil {
		return names
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []string
	for _, n := range names {
		if at, ok := s.ensured[n]; ok && now.Sub(at) < catchUpEnsureInterval {
			continue
		}
		due = append(due, n)
	}
	return due
}

// markEnsured records a successful partitions pass for names at now.
func (s *catchUpState) markEnsured(names []string, now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ensured == nil {
		s.ensured = map[string]time.Time{}
	}
	for _, n := range names {
		s.ensured[n] = now
	}
}

// catchUp delivers to every behind sink of sinks what it missed. A sink's
// failure is logged and leaves it behind; it is never returned, so it holds
// only that sink. The error is the catch-up's own (the database).
func (d securityDelivery) catchUp(ctx context.Context, sinks []Sink) error {
	if len(sinks) == 0 {
		return nil
	}
	names := sinkNames(sinks)
	now := time.Now()
	if due := d.state.ensureDue(names, now); len(due) > 0 {
		if _, err := d.db.Exec(ctx, ensureSinkPartitionsSQL, due); err != nil {
			if sinkWentAway(err) {
				return nil // a sink was deleted mid-pass: the next tick reads the set again
			}
			return fmt.Errorf("security audit catch-up: ensure positions: %w", err)
		}
		d.state.markEnsured(due, now)
	}
	rows, err := d.db.Query(ctx, behindSinksSQL, names)
	if err != nil {
		return fmt.Errorf("security audit catch-up: find behind sinks: %w", err)
	}
	behind := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("security audit catch-up: find behind sinks: %w", err)
		}
		behind[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("security audit catch-up: find behind sinks: %w", err)
	}
	for _, s := range sinks {
		if !behind[s.Name()] {
			releaseTurn(d.db, s.Name(), catchUpPass) // nothing to catch up
			continue
		}
		if ctx.Err() != nil {
			return nil // the next tick goes on
		}
		n, err := d.catchUpSink(ctx, s)
		switch {
		case err == nil:
			d.logger.Info("auditexport: security audit sink caught up from the durable store",
				"sink", s.Name(), "events", n)
		case sinkWentAway(err):
			// Deleted during the pass: nothing left to catch up.
		case isHeld(err), sinkBusy(err):
			d.logger.Debug("auditexport: security audit catch-up held by the sink; it goes on next pass",
				"sink", s.Name(), "events", n, "err", err)
		default:
			// Holds only this sink: its positions stay, the next pass
			// resumes from them, and the outbox and the other sinks go on.
			d.logger.Warn("auditexport: security audit catch-up of a sink failed; it stays behind and is retried",
				"sink", s.Name(), "events", n, "err", err)
		}
	}
	return nil
}

// catchUpSink sends one sink pages of what it missed, under the sink lock,
// until it has none left or catchUpPagesPerPass. It answers the rows sent.
func (d securityDelivery) catchUpSink(ctx context.Context, sink Sink) (int, error) {
	unlock, err := lockSinkFor(ctx, d.db, sink.Name(), catchUpPass)
	if err != nil {
		return 0, err
	}
	defer unlock()
	total := 0
	for range catchUpPagesPerPass {
		n, err := d.catchUpPage(ctx, sink)
		total += n
		if err != nil || n < catchUpPageSize {
			return total, err
		}
	}
	return total, nil
}

// catchUpPage sends one page, re-sent with new values when the delivery_seq
// counter moved under it.
func (d securityDelivery) catchUpPage(ctx context.Context, sink Sink) (int, error) {
	for attempt := 1; ; attempt++ {
		n, err := d.catchUpAttempt(ctx, sink)
		if !errors.Is(err, errSeqMoved) {
			return n, err
		}
		if attempt >= maxSeqAttempts {
			return 0, fmt.Errorf("catch-up page re-sent %d times: %w", attempt, err)
		}
	}
}

func (d securityDelivery) catchUpAttempt(ctx context.Context, sink Sink) (int, error) {
	st, err := d.readSecurityState(ctx, sink.Name())
	if err != nil || st.sinkID == "" {
		return 0, err
	}
	events, skip, err := d.readCatchUp(ctx, st.pos)
	if err != nil || len(events) == 0 {
		return 0, err
	}
	return len(events), d.deliver(ctx, sink, st, events, skip)
}

// readCatchUp reads one page of the durable rows above pos. A row that does
// not decode (dead-lettered under DecodeSinkName when the outbox exported
// it) is answered in skip: its position is settled, it is not sent.
func (d securityDelivery) readCatchUp(ctx context.Context, pos map[string]securityPosition) ([]Event, map[string]bool, error) {
	partitions := make([]string, 0, len(pos))
	lasts := make([]int64, 0, len(pos))
	for p, v := range pos {
		if p == "" {
			continue // the stream's start row of a table relay, never a partition
		}
		partitions = append(partitions, p)
		lasts = append(lasts, v.lastID)
	}
	if len(partitions) == 0 {
		return nil, nil, nil
	}
	rows, err := d.db.Query(ctx, catchUpRowsSQL, partitions, lasts, catchUpPageSize)
	if err != nil {
		return nil, nil, fmt.Errorf("read the durable store: %w", err)
	}
	records, err := securityaudit.ScanRecords(rows)
	if err != nil {
		return nil, nil, fmt.Errorf("read the durable store: %w", err)
	}
	events := make([]Event, 0, len(records))
	var skip map[string]bool
	for _, r := range records {
		e, err := FromSecurityRecord(r)
		if err != nil {
			d.logger.Warn("auditexport: a durable security audit row cannot be decoded; the catch-up skips it (its dead letter was recorded at export)",
				"seq", r.Seq, "partition", r.PartitionKey, "partition_seq", r.PartitionSeq)
			e = undecodableEvent(r)
			e.Chain = &Chain{Partition: r.PartitionKey, Sequence: r.PartitionSeq, Hash: hex.EncodeToString(r.Hash[:])}
			if skip == nil {
				skip = map[string]bool{}
			}
			skip[e.EventID] = true
		}
		events = append(events, e)
	}
	if err := checkSecurityChains(events); err != nil {
		return nil, nil, err
	}
	return events, skip, nil
}
