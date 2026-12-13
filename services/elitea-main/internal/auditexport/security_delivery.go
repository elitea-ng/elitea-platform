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

// ensureSecurityCursorsSQL gives each sink a position on every partition of
// a batch ($1 sink names, $2 partitions). A new position starts at 0: the
// outbox offers only rows not yet exported, so nothing older is replayed.
const ensureSecurityCursorsSQL = `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
SELECT 'security_audit', k.id, p.partition_key, 0, 0
  FROM elitea_runtime.audit_export_sinks k
 CROSS JOIN unnest($2::text[]) AS p(partition_key)
 WHERE k.name = ANY($1::text[])
   -- A project sink holds positions on its own project's partition only
   -- (E4.13a): never the platform partition "0" or another project's.
   AND (k.origin <> 'project' OR p.partition_key = '' OR p.partition_key = k.project_id::text)
ON CONFLICT (stream, sink_id, partition_key) DO NOTHING`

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
const advanceSecurityCursorSQL = `
UPDATE elitea_runtime.audit_export_cursors
   SET last_id = greatest(last_id, coalesce($3::bigint, last_id)),
       last_chain_sequence = CASE WHEN $3::bigint IS NULL THEN last_chain_sequence ELSE greatest(coalesce(last_chain_sequence, 0), $3::bigint) END,
       last_chain_hash = CASE WHEN $3::bigint IS NULL OR $3::bigint < coalesce(last_chain_sequence, 0) THEN last_chain_hash ELSE $4::bytea END,
       delivery_seq = greatest(delivery_seq, $5::bigint),
       last_link_id = greatest(last_link_id, $6::bigint),
       updated_at = clock_timestamp()
 WHERE stream = 'security_audit' AND sink_id = $1::uuid AND partition_key = $2`

// securityDelivery delivers security_audit batches to each sink from its
// own positions.
type securityDelivery struct {
	db      DB
	timeout time.Duration
	logger  *slog.Logger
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
// set): the delivery then does not make them.
func (d securityDelivery) send(ctx context.Context, sinks []Sink, managed bool, events []Event) error {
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
	}
	if _, err := d.db.Exec(ctx, ensureSecurityCursorsSQL, names, partitions); err != nil {
		return fmt.Errorf("security audit export: ensure positions: %w", err)
	}
	var errs, held []error
	for _, s := range sinks {
		switch err := d.deliverTo(ctx, s, events); {
		case err == nil:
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
func (d securityDelivery) deliverTo(ctx context.Context, sink Sink, events []Event) error {
	unlock, err := lockSinkSession(ctx, d.db, sink.Name(), 2*d.timeout+30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	for attempt := 1; ; attempt++ {
		err := d.attempt(ctx, sink, events)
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

func (d securityDelivery) attempt(ctx context.Context, sink Sink, events []Event) error {
	rows, err := d.db.Query(ctx, securityPositionsSQL, sink.Name())
	if err != nil {
		return fmt.Errorf("read positions: %w", err)
	}
	var (
		sinkID  string
		counter int64
		stored  StoredFilter
		scope   SinkScope
		pos     = map[string]securityPosition{}
	)
	for rows.Next() {
		var (
			p string
			v securityPosition
		)
		if err := rows.Scan(&sinkID, &p, &v.lastID, &counter,
			&stored.Sources, &stored.MinSeverity, &stored.Categories, &stored.Projects, &stored.Types, &stored.ContentLevel,
			&scope.Origin, &scope.ProjectID); err != nil {
			rows.Close()
			return fmt.Errorf("read positions: %w", err)
		}
		pos[p] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read positions: %w", err)
	}
	if sinkID == "" {
		return ErrCursorMoved // the sink record went away between ensure and read
	}

	// Pending links first (one query across the sink's partitions), then
	// the events above each partition's position.
	var (
		batch      []Event
		partOf     []string
		linkIDs    []int64
		linkCount  int
		partitions []string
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
	filter := ScopedFilter(stored, scope)
	var dropped []Event
	for _, e := range events {
		p := e.Chain.Partition
		if e.Chain.Sequence <= pos[p].lastID {
			continue // this sink settled it on an earlier attempt of the batch
		}
		if !filter.Admits(e) {
			dropped = append(dropped, e)
			continue
		}
		batch = append(batch, e)
		partOf = append(partOf, p)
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
