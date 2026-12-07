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
	"time"

	"github.com/jackc/pgx/v5"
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
 WHERE k.origin = 'operator' AND k.name = ANY($1::text[])
ON CONFLICT (stream, sink_id, partition_key) DO NOTHING`

// securityPositionsSQL reads a sink's security_audit positions and its
// counter ($1 sink name).
const securityPositionsSQL = `
SELECT c.sink_id::text, c.partition_key, c.last_id, c.last_link_id, k.delivery_seq_next
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = 'security_audit' AND k.origin = 'operator' AND k.name = $1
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
func (d securityDelivery) send(ctx context.Context, sink Sink, events []Event) error {
	sinks := sinksOf(sink)
	names := make([]string, len(sinks))
	types := make([]string, len(sinks))
	for i, s := range sinks {
		names[i], types[i] = s.Name(), sinkType(s.Name())
	}
	var partitions []string
	seen := map[string]bool{}
	for _, e := range events {
		p := securityPartition(e)
		if !seen[p] {
			seen[p] = true
			partitions = append(partitions, p)
		}
	}
	if _, err := d.db.Exec(ctx, ensureSinksSQL, names, types, true); err != nil {
		return fmt.Errorf("security audit export: ensure sink records: %w", err)
	}
	if _, err := d.db.Exec(ctx, ensureSecurityCursorsSQL, names, partitions); err != nil {
		return fmt.Errorf("security audit export: ensure positions: %w", err)
	}
	var errs []error
	for _, s := range sinks {
		if err := d.deliverTo(ctx, s, events); err != nil {
			errs = append(errs, fmt.Errorf("sink %s: %w", s.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// securityPartition is the position key of a security audit event: its chain
// partition ("" for an event without one, which is never skipped).
func securityPartition(e Event) string {
	if e.Chain == nil {
		return ""
	}
	return e.Chain.Partition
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
	lastID, lastLink int64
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
		pos     = map[string]securityPosition{}
		order   []string
	)
	for rows.Next() {
		var (
			p string
			v securityPosition
		)
		if err := rows.Scan(&sinkID, &p, &v.lastID, &v.lastLink, &counter); err != nil {
			rows.Close()
			return fmt.Errorf("read positions: %w", err)
		}
		pos[p] = v
		order = append(order, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read positions: %w", err)
	}
	if sinkID == "" {
		return ErrCursorMoved // the sink record went away between ensure and read
	}

	// Pending links first (every partition the sink has a position on),
	// then the events above each partition's position.
	var (
		batch      []Event
		partOf     []string
		linkIDs    []int64
		linkCount  int
		partitions []string
	)
	for _, p := range order {
		if p == "" {
			continue
		}
		part := p
		links, linkEvents, err := readLinks(ctx, d.db, StreamSecurityAudit, &part, pos[p].lastLink)
		if err != nil {
			return err
		}
		for i := range links {
			batch = append(batch, linkEvents[i])
			partOf = append(partOf, p)
			linkIDs = append(linkIDs, links[i].id)
		}
	}
	linkCount = len(batch)
	for _, e := range events {
		p := securityPartition(e)
		if e.Chain != nil && e.Chain.Sequence > 0 && e.Chain.Sequence <= pos[p].lastID {
			continue // this sink settled it on an earlier attempt of the batch
		}
		batch = append(batch, e)
		partOf = append(partOf, p)
	}
	if len(batch) == 0 {
		return nil
	}
	for i := range batch {
		v := counter + int64(i) + 1
		batch[i].DeliverySeq = &v
	}
	sendCtx, cancel := context.WithTimeout(ctx, d.timeout)
	sendErr := sink.Send(sendCtx, batch)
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
		if c := batch[i].Chain; c != nil && c.Sequence > 0 {
			seq := c.Sequence
			sp.seq = &seq
			sp.hash, _ = hex.DecodeString(c.Hash)
		}
	}
	if err := d.record(ctx, sinkID, counter, counter+int64(settled), partitions, parts); err != nil {
		if errors.Is(err, errSeqMoved) {
			return err
		}
		return errors.Join(sendErr, fmt.Errorf("record delivery: %w", err))
	}
	return sendErr
}

// record settles what the sink received, with the counter's compare-and-set.
func (d securityDelivery) record(ctx context.Context, sinkID string, seq, last int64, partitions []string, parts map[string]*settledPart) error {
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
