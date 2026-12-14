package auditexport

// Per-sink delivery of the security_audit stream (issue 3331, ADR-0058
// section 6 "Export sinks").
//
// The security audit relay (securityaudit.Relay) has one acknowledgement per
// outbox row, so before this change the stream had no delivery_seq: a sink
// could not tell a withheld range or a cut-off tail from a quiet hour, and
// the stream had no signed checkpoint. Now SecurityExporter, given the
// database (Service.SecurityExporter), drives each sink of the fan-out from
// positions of its own, like the table relays:
//
//   - one row of elitea_runtime.audit_export_cursors per (security_audit,
//     sink, chain partition), last_id the last partition sequence the sink
//     settled, plus the chain values the checkpoint vouches for;
//   - under the sink lock (shared with every other stream of the sink), the
//     events the sink has not settled are stamped from the sink's one
//     delivery_seq counter and sent, with the pending chain links (E4.15a)
//     first;
//   - what the sink settled is recorded in one transaction with the
//     counter's compare-and-set (errSeqMoved: re-sent with new values).
//
// Export still returns an error when any sink failed, so the rows stay
// pending; a sink that already settled them skips them on the retry by its
// position, not by the in-memory memo alone (a restart keeps it).
//
// The checkpoint pass runs on a checkpoint-only table relay of the stream
// (securityAuditCheckpointSpec), over these positions.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// securityAuditCheckpointSpec is the stream spec of the security_audit
// checkpoint relay: it reads no rows (the security audit relay delivers),
// only signs checkpoints over the positions securityDelivery keeps.
var securityAuditCheckpointSpec = streamSpec{
	stream:         StreamSecurityAudit,
	partitioned:    true,
	checkpointOnly: true,
}

// securityCursorStartSQL is where a sink's new position on a partition
// starts (alias k the sink record, p.partition_key the partition): after
// the partition's last row written before the sink started
// (securitySinkStartSQL), so its history is never replayed, and never
// after a row still pending in the outbox, which the outbox delivers. Rows
// written after the sink started and exported before it had a position (it
// was not served: project_sinks_enabled or the administrator sink switch
// off, issue 3628) are above the start, and the catch-up delivers them.
const securityCursorStartSQL = `least(
         coalesce((SELECT d.partition_seq FROM elitea_identity.security_audit_events d
                    WHERE d.partition_key = p.partition_key AND d.created_at < ` + securitySinkStartSQL + `
                    ORDER BY d.partition_seq DESC LIMIT 1), 0),
         coalesce((SELECT min(o.partition_seq) - 1 FROM elitea_runtime.security_audit_outbox o
                    WHERE o.partition_key = p.partition_key AND o.exported_at IS NULL), 9223372036854775807))`

// securitySinkStartSQL is when a sink record (alias k) started receiving:
// its creation, or for an operator sink its last change. An operator sink
// is served whenever it is configured, so it lacks a position only on a
// partition with nothing since it last changed, or after the operator
// removed it (its record kept for its dead letters, disabled, its
// positions deleted) and configured it again, which starts it at the
// newest row as a new sink, never at its first creation.
const securitySinkStartSQL = `(CASE WHEN k.origin = 'operator' THEN greatest(k.created_at, k.updated_at) ELSE k.created_at END)`

// ensureSecurityCursorsSQL gives each sink a position on every partition of
// a batch ($1 sink names, $2 partitions), starting at securityCursorStartSQL.
// The positions are created through the owner function of shared 0391
// (positionStartSQL, issue 3673), which accepts a start at most the
// partition's head.
var ensureSecurityCursorsSQL = `
WITH wanted AS MATERIALIZED (
    SELECT k.id AS sink_id, p.partition_key, ` + securityCursorStartSQL + ` AS start_id
      FROM elitea_runtime.audit_export_sinks k
     CROSS JOIN unnest($2::text[]) AS p(partition_key)
     WHERE k.name = ANY($1::text[])
       -- A project sink holds positions on its own project's partition only
       -- (E4.13a): never the platform partition "0" or another project's.
       AND (k.origin <> 'project' OR p.partition_key = '' OR p.partition_key = k.project_id::text)
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors c
                        WHERE c.stream = 'security_audit' AND c.sink_id = k.id AND c.partition_key = p.partition_key)
)
SELECT 1 FROM wanted AS w
 WHERE ` + positionStartSQL("'security_audit'", "w.sink_id", "w.partition_key", "0", "w.start_id")

// batchPositionsSQL reads the positions of sinks ($1 names) on the
// partitions of a batch ($2), without the sink lock: a position only moves
// forward, so a stale read can only defer a sink that has just caught up
// (it then receives the batch from the durable store), never send a sink
// rows out of order.
const batchPositionsSQL = `
SELECT k.name, c.partition_key, c.last_id
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = 'security_audit' AND k.name = ANY($1::text[]) AND c.partition_key = ANY($2::text[])
   AND ` + ownPartitionSQL

// behindSinks names the sinks whose position on a partition of the batch is
// below the batch's first event of that partition: they missed exported
// rows and catch up from the durable store (errSinkBehind).
func (d securityDelivery) behindSinks(ctx context.Context, names []string, events []Event) (map[string]bool, error) {
	first := map[string]int64{}
	var partitions []string
	for _, e := range events {
		p := e.Chain.Partition
		if _, ok := first[p]; !ok {
			first[p] = e.Chain.Sequence
			partitions = append(partitions, p)
		}
	}
	rows, err := d.db.Query(ctx, batchPositionsSQL, names, partitions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	behind := map[string]bool{}
	for rows.Next() {
		var (
			name, p string
			last    int64
		)
		if err := rows.Scan(&name, &p, &last); err != nil {
			return nil, err
		}
		if last+1 < first[p] {
			behind[name] = true
		}
	}
	return behind, rows.Err()
}

// securityPositionsSQL reads a sink's security_audit positions, its counter
// and its filter (E4.1b) ($1 sink name).
const securityPositionsSQL = `
SELECT c.sink_id::text, c.partition_key, c.last_id, k.delivery_seq_next,
       ` + sinkFilterColumns + `, ` + sinkScopeColumns + `
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = 'security_audit' AND k.name = $1 AND ` + ownPartitionSQL + `
 ORDER BY c.partition_key`

// advanceSecurityCursorSQL records one partition's settled part ($1 sink id,
// $2 partition, $3 last partition sequence settled or NULL for links only,
// $4 its hash, $5 the partition's last delivery_seq, $6 last link id).
// The owner function of shared 0391 writes it (issue 3673): forward only,
// onto a stored partition sequence. It is false when the sink holds no
// position on the partition, which the record skips.
const advanceSecurityCursorSQL = `
SELECT elitea_runtime.audit_export_security_position_advance(
    $1::uuid, $2::text, $3::bigint, $4::bytea, $5::bigint, $6::bigint)`

// securityDelivery delivers security_audit batches to each sink from its
// own positions.
type securityDelivery struct {
	db      DB
	timeout time.Duration
	logger  *slog.Logger
	// state is the catch-up's memory across passes (security_catchup.go).
	state *catchUpState
}

// sinksOf lists the sinks behind s: the members of a fan-out, or s.
func sinksOf(s Sink) []Sink {
	if f, ok := s.(Fanout); ok {
		return f
	}
	return []Sink{s}
}

// send delivers events (already chain-checked) to every sink. It returns an
// error when any sink did not settle all of them.
//
// managed reports that the records belong to a provider (the dynamic sink
// set): the delivery then does not make them. skip names (by EventID) the
// placeholders of dead-lettered records: settled, never sent.
func (d securityDelivery) send(ctx context.Context, sinks []Sink, managed bool, events []Event, skip map[string]bool) error {
	names := make([]string, len(sinks))
	types := make([]string, len(sinks))
	for i, s := range sinks {
		names[i], types[i] = s.Name(), sinkType(s.Name())
	}
	if err := checkSecurityChains(events); err != nil {
		return err
	}
	var partitions []string
	seen := map[string]bool{}
	for _, e := range events {
		p := e.Chain.Partition
		if !seen[p] {
			seen[p] = true
			partitions = append(partitions, p)
		}
	}
	if !managed {
		if _, err := d.db.Exec(ctx, ensureSinksSQL, names, types, true); err != nil {
			return fmt.Errorf("security audit export: ensure sink records: %w", err)
		}
		if _, err := d.db.Exec(ctx, enableSinksSQL, names); err != nil {
			return fmt.Errorf("security audit export: enable sink records: %w", err)
		}
	}
	if _, err := d.db.Exec(ctx, ensureSecurityCursorsSQL, names, partitions); err != nil {
		return fmt.Errorf("security audit export: ensure positions: %w", err)
	}
	behind, err := d.behindSinks(ctx, names, events)
	if err != nil {
		return fmt.Errorf("security audit export: read positions: %w", err)
	}
	var errs, held []error
	for _, s := range sinks {
		if behind[s.Name()] {
			// Behind the batch: deferred to the catch-up without taking
			// the sink lock, which a catch-up of this sink may hold while
			// it sends (a slow sink holds only itself).
			d.logger.Debug("auditexport: security audit sink is catching up; the batch reaches it from the durable store",
				"sink", s.Name())
			continue
		}
		switch err := d.deliverTo(ctx, s, events, skip); {
		case err == nil, errors.Is(err, errSinkBehind):
		case isHeld(err):
			// Held for an indexer acknowledgement or a back-off, not failed.
			held = append(held, fmt.Errorf("sink %s: %w", s.Name(), err))
		default:
			errs = append(errs, fmt.Errorf("sink %s: %w", s.Name(), err))
		}
	}
	if len(errs) == 0 && len(held) > 0 {
		return fmt.Errorf("%w: %w", securityaudit.ErrExportHeld, errors.Join(held...))
	}
	return errors.Join(append(errs, held...)...)
}

// errSecurityChainMissing refuses a security audit event without a usable
// chain: every outbox row is chained (FromSecurityRecord always sets the
// partition, a sequence of at least 1 and the hex hash), and a sink's
// position skips what it settled by that chain position. An event without
// one could not be skipped, so a retry for a sink that was down would send
// it again to the healthy sinks; it is refused before anything is sent.
var errSecurityChainMissing = errors.New("security audit event without a chain position")

// checkSecurityChains checks every event of a batch has a chain partition,
// a sequence and a decodable 32-byte hash, so the positions it settles are
// exact.
func checkSecurityChains(events []Event) error {
	for _, e := range events {
		c := e.Chain
		if c == nil || c.Sequence < 1 || strings.TrimSpace(c.Partition) == "" {
			return fmt.Errorf("%w: %s", errSecurityChainMissing, e.Ref())
		}
		if raw, err := hex.DecodeString(c.Hash); err != nil || len(raw) != 32 {
			return fmt.Errorf("%w: %s has no valid chain hash", errSecurityChainMissing, e.Ref())
		}
	}
	return nil
}

// deliverTo sends one sink what it has not settled, under the sink lock.
func (d securityDelivery) deliverTo(ctx context.Context, sink Sink, events []Event, skip map[string]bool) error {
	unlock, err := lockSinkSession(ctx, d.db, sink.Name(), 2*d.timeout+30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	for attempt := 1; ; attempt++ {
		err := d.attempt(ctx, sink, events, skip)
		if !errors.Is(err, errSeqMoved) {
			return err
		}
		if attempt >= maxSeqAttempts {
			return fmt.Errorf("batch re-sent %d times: %w", attempt, err)
		}
		d.logger.Debug("auditexport: delivery_seq counter moved during a security audit send; re-sending with new values",
			"sink", sink.Name())
	}
}

// securityPosition is one partition's position of a sink.
type securityPosition struct {
	lastID int64
}

// settledPart is what a sink settled of one partition.
type settledPart struct {
	seq      *int64
	hash     []byte
	delivery int64
	link     int64
}

// securitySinkState is a sink's record and its security_audit positions,
// read under the sink lock.
type securitySinkState struct {
	sinkID  string
	counter int64
	stored  StoredFilter
	scope   SinkScope
	pos     map[string]securityPosition
}

// readSecurityState reads a sink's positions, counter, filter and scope. An
// empty sinkID means the record has no security_audit position (yet).
func (d securityDelivery) readSecurityState(ctx context.Context, name string) (securitySinkState, error) {
	st := securitySinkState{pos: map[string]securityPosition{}}
	rows, err := d.db.Query(ctx, securityPositionsSQL, name)
	if err != nil {
		return st, fmt.Errorf("read positions: %w", err)
	}
	for rows.Next() {
		var (
			p string
			v securityPosition
		)
		if err := rows.Scan(&st.sinkID, &p, &v.lastID, &st.counter,
			&st.stored.Sources, &st.stored.MinSeverity, &st.stored.Categories, &st.stored.Projects, &st.stored.Types, &st.stored.ContentLevel,
			&st.scope.Origin, &st.scope.ProjectID); err != nil {
			rows.Close()
			return st, fmt.Errorf("read positions: %w", err)
		}
		st.pos[p] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, fmt.Errorf("read positions: %w", err)
	}
	return st, nil
}

// errSinkBehind defers an outbox batch for a sink whose position on one of
// the batch's partitions is below the batch (issue 3628): the rows between
// were exported while the sink was not served (project_sinks_enabled or
// the administrator sink switch off), so it must receive them first, and
// they are in the durable store only. The batch is not sent to it; the
// catch-up (security_catchup.go) delivers everything from its position, in
// chain order, these rows included once they are marked exported. A
// deferred sink never holds the outbox.
var errSinkBehind = errors.New("security audit sink is behind the outbox batch; it catches up from the durable store")

// afterPositions keeps the events of a batch a sink has not settled, in
// order. An event above the next position of its partition (a gap: the
// sink missed rows) defers the whole batch for the sink (errSinkBehind).
// A partition without a position for the sink (another project's, for a
// project sink) is not checked: the sink's filter drops its events.
func afterPositions(pos map[string]securityPosition, events []Event) ([]Event, error) {
	next := map[string]int64{}
	out := make([]Event, 0, len(events))
	for _, e := range events {
		p := e.Chain.Partition
		v, ok := pos[p]
		if !ok {
			out = append(out, e)
			continue
		}
		last, seen := next[p]
		if !seen {
			last = v.lastID
		}
		switch seq := e.Chain.Sequence; {
		case seq <= last:
			continue // this sink settled it on an earlier attempt of the batch
		case seq != last+1:
			return nil, fmt.Errorf("%w: partition %s position %d, batch at %d", errSinkBehind, p, last, seq)
		default:
			next[p] = seq
			out = append(out, e)
		}
	}
	return out, nil
}

func (d securityDelivery) attempt(ctx context.Context, sink Sink, events []Event, skip map[string]bool) error {
	st, err := d.readSecurityState(ctx, sink.Name())
	if err != nil {
		return err
	}
	if st.sinkID == "" {
		return ErrCursorMoved // the sink record went away between ensure and read
	}
	pending, err := afterPositions(st.pos, events)
	if err != nil {
		return err
	}
	return d.deliver(ctx, sink, st, pending, skip)
}

// deliver sends a sink its pending links and then events (already above
// its positions, in chain order per partition), stamped from its
// delivery_seq counter, and records what it settled. skip names events
// (by EventID) that are settled without being sent: a durable store row
// the catch-up cannot decode (its dead letter was recorded when the outbox
// row was exported).
func (d securityDelivery) deliver(ctx context.Context, sink Sink, st securitySinkState, events []Event, skip map[string]bool) error {
	sinkID, counter, scope := st.sinkID, st.counter, st.scope
	var partitions []string

	// Pending links first (one query across the sink's partitions), then
	// the events above each partition's position.
	var (
		batch     []Event
		partOf    []string
		linkIDs   []int64
		linkCount int
	)
	links, linkEvents, err := readSinkLinks(ctx, d.db, StreamSecurityAudit, sinkID)
	if err != nil {
		return err
	}
	withProjectTenant(linkEvents, scope.Project())
	for i, l := range links {
		batch = append(batch, linkEvents[i])
		partOf = append(partOf, l.partition)
		linkIDs = append(linkIDs, l.id)
	}
	linkCount = len(batch)
	// The sink's filter (E4.1b) applies before the stamp: a dropped event
	// takes no delivery_seq; its position is settled with the batch.
	// A project sink is forced to its project here, on every send (E4.13a).
	filter := ScopedFilter(st.stored, scope)
	var dropped []Event
	for _, e := range events {
		if skip[e.EventID] || !filter.Admits(e) {
			dropped = append(dropped, e)
			continue
		}
		batch = append(batch, e)
		partOf = append(partOf, e.Chain.Partition)
	}
	if len(batch) == 0 {
		if len(dropped) == 0 {
			return nil
		}
		return d.record(ctx, sinkID, counter, counter, droppedParts(dropped))
	}
	for i := range batch {
		v := counter + int64(i) + 1
		batch[i].DeliverySeq = &v
	}
	sendCtx, cancel := context.WithTimeout(ctx, d.timeout)
	sendErr := sink.Send(withSinkAckHold(sendCtx, d.db, sinkID), batch)
	cancel()
	settled := settledCount(sendErr, len(batch))
	if settled == 0 {
		return sendErr
	}
	parts := map[string]*settledPart{}
	for i := 0; i < settled; i++ {
		p := partOf[i]
		sp, ok := parts[p]
		if !ok {
			sp = &settledPart{}
			parts[p] = sp
			partitions = append(partitions, p)
		}
		sp.delivery = *batch[i].DeliverySeq
		if i < linkCount {
			sp.link = linkIDs[i]
			continue
		}
		// checkSecurityChains vouched for the chain and its hash.
		c := batch[i].Chain
		seq := c.Sequence
		sp.seq = &seq
		hash, err := hex.DecodeString(c.Hash)
		if err != nil {
			return fmt.Errorf("record delivery: %s: %w", batch[i].Ref(), err)
		}
		sp.hash = hash
	}
	if settled == len(batch) {
		// The whole batch settled: the events the filter dropped settle
		// with it (their partitions' positions move past them).
		for _, e := range dropped {
			p := e.Chain.Partition
			if _, ok := parts[p]; !ok {
				parts[p] = &settledPart{}
				partitions = append(partitions, p)
			}
			mergeDropped(parts[p], e)
		}
	}
	if err := d.record(ctx, sinkID, counter, counter+int64(settled), settledParts{partitions, parts}); err != nil {
		if errors.Is(err, errSeqMoved) {
			return err
		}
		return errors.Join(sendErr, fmt.Errorf("record delivery: %w", err))
	}
	return sendErr
}

// settledParts is what one attempt settled, per partition, in order.
type settledParts struct {
	partitions []string
	parts      map[string]*settledPart
}

// droppedParts settles events the filter dropped, with no delivery_seq.
func droppedParts(events []Event) settledParts {
	out := settledParts{parts: map[string]*settledPart{}}
	for _, e := range events {
		p := e.Chain.Partition
		if _, ok := out.parts[p]; !ok {
			out.parts[p] = &settledPart{}
			out.partitions = append(out.partitions, p)
		}
		mergeDropped(out.parts[p], e)
	}
	return out
}

// mergeDropped moves a partition's settled part past a dropped event: its
// chain position, never its delivery_seq.
func mergeDropped(sp *settledPart, e Event) {
	if sp.seq != nil && *sp.seq >= e.Chain.Sequence {
		return
	}
	hash, err := hex.DecodeString(e.Chain.Hash) // checkSecurityChains vouched for it
	if err != nil {
		return
	}
	seq := e.Chain.Sequence
	sp.seq, sp.hash = &seq, hash
}

// record settles what the sink received, with the counter's compare-and-set.
func (d securityDelivery) record(ctx context.Context, sinkID string, seq, last int64, settled settledParts) error {
	partitions, parts := settled.partitions, settled.parts
	ctx = context.WithoutCancel(ctx)
	conn, err := d.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var current int64
		if err := tx.QueryRow(ctx, lockSinkCounterSQL, sinkID).Scan(&current); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCursorMoved
			}
			return err
		}
		if current != seq {
			return errSeqMoved
		}
		for _, p := range partitions {
			sp := parts[p]
			// The result is false for a partition the sink holds no
			// position on (a project sink and another project's partition,
			// whose events its scope dropped): nothing to record there.
			if _, err := tx.Exec(ctx, advanceSecurityCursorSQL, sinkID, p, sp.seq, sp.hash, sp.delivery, sp.link); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, advanceCounterSQL, sinkID, last)
		return err
	})
}

// lockSinkSession takes the sink lock (sinkLockKey) on a pooled connection
// kept until unlock; see AuditEventsRelay.lockSink.
func lockSinkSession(ctx context.Context, db DB, sink string, wait time.Duration) (func(), error) {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("sink lock: acquire: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if _, err := conn.Exec(waitCtx, `SELECT pg_advisory_lock($1)`, sinkLockKey(sink)); err != nil {
		_ = conn.Hijack().Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("sink lock: %w", err)
	}
	return func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, sinkLockKey(sink)); err != nil {
			_ = conn.Hijack().Close(unlockCtx)
			return
		}
		conn.Release()
	}, nil
}
