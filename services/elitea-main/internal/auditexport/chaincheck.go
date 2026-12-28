package auditexport

// The chain continuity check of the export (ADR-0058 decision 6 "Gap
// detection at the receiver", story E4.8a, issue 2395).
//
// Before a batch is sent, every row that carries chain fields is checked
// against the row before it in its chain partition (and, on the signal
// ledger, its epoch): its prev_hash must equal that row's hash, and that row
// must exist. The row before it is taken from the same batch, from the
// cursor's last chain values when they name it (the hash the sink already
// received), or else from ONE lookup per batch on the source chain table.
// Export order is not chain order on every stream: admin_audit and
// run_steps are read in (export_txid, id) order while their sequence is
// given under a head lock held to commit, and the security audit outbox is
// read with SKIP LOCKED. So the check never assumes the previous row of the
// batch is the previous link: two concurrent writers whose rows are exported
// as seq 6 then seq 5 do not read as a break. A row whose predecessor is
// missing is a break (a sequence gap), unless retention pruned it.
//
// The check runs on the rows the relay read, before any sink-side filter or
// transform, so every sink sees the same result. It checks links only:
// recomputing each row's hash is the scheduled verifier (E3.12).
//
// # What a break does
//
// The break is recorded in elitea_runtime.audit_export_chain_state (shared
// 0320). The insert is the decision: the first inserter, whatever the
// replica or sink, raises one platform.chain_broken in the same transaction;
// later passes and other sinks find the row and raise nothing. A partition
// whose open break is at or before a position records no further break. The
// export keeps sending, and every event of the partition from the break on
// carries chain.status "broken_since=<sequence>".
//
// # Re-anchor
//
// A re-anchor (reanchor.go, E4.15a) acknowledges a break at a position
// between the break and the head. Events from the break to that position
// keep the mark; events after it carry none. A break found after it is a new
// chain state row: it is recorded, raises platform.chain_broken and marks
// again.
//
// # Unverifiable is never intact
//
// On the signal ledger the first row of each epoch after the first is the
// signed epoch link. The check verifies it with the mounted signing keys and
// compares the previous epoch with it (securitysignal.CheckEpochStart). A
// link whose signature fails, or a previous epoch that is stored and does
// not match the link (even when the link is unsigned), or an epoch missing
// with no prune or hold to explain it, is a break. A link that is unsigned
// (the key was missing when it was written), signed with a key the relay
// does not hold, or that closes an epoch retention pruned, cannot be
// vouched for: the epoch's events carry chain.status
// "unverifiable_since=<sequence>" and no signal is raised (the key posture
// reports a missing key). On admin_audit a predecessor below the retention
// anchor marks its row unverifiable the same way.

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// chain.status values. The schema's pattern (libs/jsonschema/audit/v1)
// allows exactly these two prefixes.
const (
	ChainStatusBrokenSince       = "broken_since="
	ChainStatusUnverifiableSince = "unverifiable_since="
)

// Chain state statuses (elitea_runtime.audit_export_chain_state.status).
const (
	chainStateBroken       = "broken"
	chainStateUnverifiable = "unverifiable"
)

// ChainSignaller raises platform.chain_broken for one break on tx, the
// transaction that records it (securitysignal.Ingester.IngestChainBreak).
type ChainSignaller func(ctx context.Context, tx pgx.Tx, b securitysignal.ChainBreak) error

// ChainCheck is what the chain check needs besides the database: the
// signaller (nil: a break is recorded and marked, an error is logged, and
// its signal stays pending until a process with a signaller raises it)
// and the public keys of the signing key that verify epoch links (nil: no
// key held, so every signed link is unverifiable).
type ChainCheck struct {
	Signal ChainSignaller
	Keys   securitysignal.LinkKeySource
	// Signer signs the hourly chain checkpoints (checkpoint.go); nil sends
	// none. Dropped raises platform.signal_dropped when checkpoints are not
	// sent because the signing key is missing.
	Signer  CheckpointSigner
	Dropped CheckpointDropSignaller
}

// chainKey is a position in a chain: partition, epoch (0 off the signal
// ledger) and sequence.
type chainKey struct {
	partition string
	epoch     int64
	seq       int64
}

func (k chainKey) before(o chainKey) bool {
	return k.epoch < o.epoch || (k.epoch == o.epoch && k.seq < o.seq)
}

// chainAnchor is a cursor's last chain values: the link the sink last
// received on a cursor that covers one chain.
type chainAnchor struct {
	ok   bool
	key  chainKey
	hash []byte
}

// chainPred is a predecessor the lookup found, or learnt was pruned.
type chainPred struct {
	hash   []byte
	pruned bool
}

// chainSource is a stream's side of the check.
type chainSource struct {
	// lookupSQL reads stored predecessors: $1 partitions, $2 epochs, $3
	// sequences (parallel arrays); each row (partition, epoch, seq, hash,
	// pruned), hash NULL when not stored.
	lookupSQL string
	// epochs: the signal ledger, whose epochs start with a signed link.
	epochs bool
	// cursorAnchor: one cursor position covers one chain partition, so the
	// cursor keeps the last chain values (admin_audit, the signal ledger).
	cursorAnchor bool
	// joinSQL, when set, reads the hash a partition's first row may start at
	// instead of the zero hash ($1 the partition): the last hash of the chain
	// that is closed to it (ADR-0068). No row: it starts at the zero hash.
	joinSQL string
}

// chainRow is one checked row of a batch.
type chainRow struct {
	idx  int
	key  chainKey
	prev []byte
	hash []byte
}

// chainFinding is a break or an unverifiable position the check found.
type chainFinding struct {
	key    chainKey
	status string
	reason string
}

// chainChecker checks one stream's batches.
type chainChecker struct {
	db     DB
	stream string
	src    chainSource
	check  ChainCheck
	logger *slog.Logger
}

// chainRows collects the rows of a batch that carry chain fields. epochs
// gives each event's epoch (nil: 0).
func chainRows(events []Event, epochs []int64) []chainRow {
	rows := make([]chainRow, 0, len(events))
	for i, e := range events {
		if e.Chain == nil || e.Chain.Sequence < 1 {
			continue // a row from before its chain: never checked
		}
		row := chainRow{idx: i, key: chainKey{partition: e.Chain.Partition, seq: e.Chain.Sequence}}
		if epochs != nil {
			row.key.epoch = epochs[i]
		}
		row.prev, _ = hex.DecodeString(e.Chain.PrevHash)
		row.hash, _ = hex.DecodeString(e.Chain.Hash)
		rows = append(rows, row)
	}
	return rows
}

// Check checks a batch, records what it found and sets chain.status on the
// events. epochs gives each event's ledger epoch (nil off the signal
// ledger); anchor is the cursor's last chain values.
func (c *chainChecker) Check(ctx context.Context, events []Event, epochs []int64, anchor chainAnchor) error {
	rows := chainRows(events, epochs)
	if len(rows) == 0 {
		return nil
	}
	findings, err := c.findings(ctx, rows, anchor)
	if err != nil {
		return fmt.Errorf("chain check: %w", err)
	}
	// Earliest first, so a partition records its first break, and a later
	// one of the same batch (out of chain order, or another epoch) is
	// skipped by brokenAt.
	slices.SortFunc(findings, compareFindings)
	state, err := c.readState(ctx, rows)
	if err != nil {
		return fmt.Errorf("chain check: read the chain state: %w", err)
	}
	local := map[int]string{}
	for _, f := range findings {
		if f.status == chainStateUnverifiable && !c.src.epochs {
			// Off the ledger an unverifiable predecessor concerns its row
			// alone: the rows after it link to it.
			for _, r := range rows {
				if r.key == f.key {
					local[r.idx] = ChainStatusUnverifiableSince + strconv.FormatInt(f.key.seq, 10)
				}
			}
			continue
		}
		if f.status == chainStateBroken && state.brokenAt(f.key) {
			continue // already broken at or before this position
		}
		if err := c.record(ctx, f); err != nil {
			return fmt.Errorf("chain check: record a chain %s at %s %d: %w", f.status, f.key.partition, f.key.seq, err)
		}
		state.add(f)
	}
	c.raisePending(ctx, state.pending)
	for _, r := range rows {
		if status := state.status(r.key); status != "" {
			events[r.idx].Chain.Status = status
		} else if status, ok := local[r.idx]; ok {
			events[r.idx].Chain.Status = status
		}
	}
	return nil
}

// findings checks every row against its predecessor and, on the ledger,
// each epoch it starts.
func (c *chainChecker) findings(ctx context.Context, rows []chainRow, anchor chainAnchor) ([]chainFinding, error) {
	inBatch := make(map[chainKey][]byte, len(rows))
	for _, r := range rows {
		inBatch[r.key] = r.hash
	}
	var (
		findings []chainFinding
		pending  []chainRow
		epochs   = map[chainKey]chainRow{} // (partition, epoch) -> its first row in the batch
	)
	for _, r := range rows {
		if c.src.epochs && r.key.seq <= 2 && r.key.epoch >= 2 {
			start := chainKey{partition: r.key.partition, epoch: r.key.epoch}
			if first, seen := epochs[start]; !seen || r.key.seq < first.key.seq {
				epochs[start] = r
			}
		}
		if r.key.seq == 1 {
			if !bytes.Equal(r.prev, securityaudit.ZeroHash[:]) {
				joined, err := c.startsAtClosedChain(ctx, r)
				if err != nil {
					return nil, err
				}
				if !joined {
					findings = append(findings, chainFinding{key: r.key, status: chainStateBroken, reason: securitysignal.ReasonChainLinkMismatch})
				}
			}
			continue
		}
		pred := chainKey{partition: r.key.partition, epoch: r.key.epoch, seq: r.key.seq - 1}
		if hash, ok := inBatch[pred]; ok {
			findings = appendLinkFinding(findings, r, hash)
			continue
		}
		if c.src.cursorAnchor && anchor.ok && anchor.key == pred {
			findings = appendLinkFinding(findings, r, anchor.hash)
			continue
		}
		pending = append(pending, r)
	}
	if len(pending) > 0 {
		preds, err := c.lookup(ctx, pending)
		if err != nil {
			return nil, err
		}
		for _, r := range pending {
			pred, ok := preds[chainKey{partition: r.key.partition, epoch: r.key.epoch, seq: r.key.seq - 1}]
			switch {
			case ok && pred.hash != nil:
				findings = appendLinkFinding(findings, r, pred.hash)
			case ok && pred.pruned:
				findings = append(findings, chainFinding{key: r.key, status: chainStateUnverifiable})
			default:
				findings = append(findings, chainFinding{key: r.key, status: chainStateBroken, reason: securitysignal.ReasonChainRowMissing})
			}
		}
	}
	for start, first := range epochs {
		f, err := c.epochStart(ctx, start, first)
		if err != nil {
			return nil, err
		}
		if f != nil {
			findings = append(findings, *f)
		}
	}
	return findings, nil
}

// startsAtClosedChain reports whether the first row of a chain starts at the
// last hash of the chain that was closed to its partition, as the switch
// writes it (ADR-0068), instead of at the zero hash.
func (c *chainChecker) startsAtClosedChain(ctx context.Context, r chainRow) (bool, error) {
	if c.src.joinSQL == "" {
		return false, nil
	}
	var end []byte
	err := c.db.QueryRow(ctx, c.src.joinSQL, r.key.partition).Scan(&end)
	var pgErr *pgconn.PgError
	const undefinedColumn = "42703"
	if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &pgErr) && pgErr.Code == undefinedColumn {
		// No such chain, or a database before the switch storage (shared 0432).
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("chain check: read the chain closed to %s: %w", r.key.partition, err)
	}
	return bytes.Equal(r.prev, end), nil
}

func compareFindings(a, b chainFinding) int {
	if c := strings.Compare(a.key.partition, b.key.partition); c != 0 {
		return c
	}
	switch {
	case a.key.before(b.key):
		return -1
	case b.key.before(a.key):
		return 1
	}
	return 0
}

func appendLinkFinding(findings []chainFinding, r chainRow, predHash []byte) []chainFinding {
	if bytes.Equal(r.prev, predHash) {
		return findings
	}
	return append(findings, chainFinding{key: r.key, status: chainStateBroken, reason: securitysignal.ReasonChainLinkMismatch})
}

// epochStart checks how an epoch of the ledger is anchored, once for the
// batch, and names the first row of the epoch in the batch when the anchor
// breaks the chain or cannot be vouched for.
func (c *chainChecker) epochStart(ctx context.Context, start chainKey, first chainRow) (*chainFinding, error) {
	verdict, err := securitysignal.CheckEpochStart(ctx, c.db, start.partition, start.epoch, c.check.Keys)
	if err != nil {
		return nil, fmt.Errorf("check the start of epoch %d of partition %s: %w", start.epoch, start.partition, err)
	}
	switch {
	case verdict.Break != nil:
		return &chainFinding{key: first.key, status: chainStateBroken, reason: securitysignal.ReasonChainEpochLink}, nil
	case !verdict.Verified():
		return &chainFinding{key: first.key, status: chainStateUnverifiable}, nil
	}
	return nil, nil
}

// lookup reads the stored predecessors of rows in one statement.
func (c *chainChecker) lookup(ctx context.Context, rows []chainRow) (map[chainKey]chainPred, error) {
	partitions := make([]string, len(rows))
	epochs := make([]int64, len(rows))
	seqs := make([]int64, len(rows))
	for i, r := range rows {
		partitions[i], epochs[i], seqs[i] = r.key.partition, r.key.epoch, r.key.seq-1
	}
	result, err := c.db.Query(ctx, c.src.lookupSQL, partitions, epochs, seqs)
	if err != nil {
		return nil, fmt.Errorf("read the previous links: %w", err)
	}
	defer result.Close()
	preds := make(map[chainKey]chainPred, len(rows))
	for result.Next() {
		var (
			k    chainKey
			pred chainPred
		)
		if err := result.Scan(&k.partition, &k.epoch, &k.seq, &pred.hash, &pred.pruned); err != nil {
			return nil, fmt.Errorf("read the previous links: %w", err)
		}
		preds[k] = pred
	}
	return preds, result.Err()
}

// brokenSpan is one break of a partition: from since to ack, or open (to the
// end of the chain) until a re-anchor acknowledges it.
type brokenSpan struct {
	since chainKey
	ack   chainKey
	open  bool
}

func (b brokenSpan) covers(k chainKey) bool {
	return !k.before(b.since) && (b.open || !b.ack.before(k))
}

// chainState is what elitea_runtime.audit_export_chain_state holds for the
// partitions of a batch.
type chainState struct {
	// broken are the breaks per partition, open and acknowledged.
	broken map[string][]brokenSpan
	// unverifiable is the earliest unverifiable position per (partition,
	// epoch).
	unverifiable map[chainKey]chainKey
	// pending are the recorded breaks whose signal was never stored.
	pending []chainFinding
}

// brokenAt reports whether a break of k's partition covers k: an open
// break at or before it, or an acknowledged one whose span holds it.
func (s *chainState) brokenAt(k chainKey) bool {
	_, ok := s.covering(k)
	return ok
}

// covering is the earliest break whose span holds k.
func (s *chainState) covering(k chainKey) (brokenSpan, bool) {
	var (
		best  brokenSpan
		found bool
	)
	for _, b := range s.broken[k.partition] {
		if b.covers(k) && (!found || b.since.before(best.since)) {
			best, found = b, true
		}
	}
	return best, found
}

// addBroken records a break, acknowledged when ack is set.
func (s *chainState) addBroken(since chainKey, ack *chainKey) {
	span := brokenSpan{since: since, open: ack == nil}
	if ack != nil {
		span.ack = *ack
	}
	s.broken[since.partition] = append(s.broken[since.partition], span)
}

func (s *chainState) add(f chainFinding) {
	switch f.status {
	case chainStateBroken:
		s.addBroken(f.key, nil)
	case chainStateUnverifiable:
		epoch := chainKey{partition: f.key.partition, epoch: f.key.epoch}
		if u, ok := s.unverifiable[epoch]; !ok || f.key.before(u) {
			s.unverifiable[epoch] = f.key
		}
	}
}

// status is the chain.status of a row at k: broken while a break's span
// holds it (from the break on, up to its re-anchor), else unverifiable from
// the epoch's unverifiable position on, else none.
func (s *chainState) status(k chainKey) string {
	if b, ok := s.covering(k); ok {
		return ChainStatusBrokenSince + strconv.FormatInt(b.since.seq, 10)
	}
	if u, ok := s.unverifiable[chainKey{partition: k.partition, epoch: k.epoch}]; ok && !k.before(u) {
		return ChainStatusUnverifiableSince + strconv.FormatInt(u.seq, 10)
	}
	return ""
}

const readChainStateSQL = `
SELECT partition_key, status, since_epoch, broken_since_sequence, coalesce(reason, ''), signal_raised,
       acknowledged_at_epoch, acknowledged_at_sequence
  FROM elitea_runtime.audit_export_chain_state
 WHERE stream = $1 AND partition_key = ANY($2::text[])`

func (c *chainChecker) readState(ctx context.Context, rows []chainRow) (*chainState, error) {
	seen := map[string]bool{}
	var partitions []string
	for _, r := range rows {
		if !seen[r.key.partition] {
			seen[r.key.partition] = true
			partitions = append(partitions, r.key.partition)
		}
	}
	result, err := c.db.Query(ctx, readChainStateSQL, c.stream, partitions)
	if err != nil {
		return nil, err
	}
	defer result.Close()
	state := &chainState{broken: map[string][]brokenSpan{}, unverifiable: map[chainKey]chainKey{}}
	for result.Next() {
		var (
			f                chainFinding
			raised           bool
			ackEpoch, ackSeq *int64
		)
		if err := result.Scan(&f.key.partition, &f.status, &f.key.epoch, &f.key.seq, &f.reason, &raised, &ackEpoch, &ackSeq); err != nil {
			return nil, err
		}
		if f.status == chainStateBroken && ackSeq != nil {
			ack := chainKey{partition: f.key.partition, seq: *ackSeq}
			if ackEpoch != nil {
				ack.epoch = *ackEpoch
			}
			state.addBroken(f.key, &ack)
		} else {
			state.add(f)
		}
		if f.status == chainStateBroken && !raised {
			state.pending = append(state.pending, f)
		}
	}
	return state, result.Err()
}

// insertChainStateSQL records a finding once ($1 stream, $2 partition, $3
// status, $4 epoch, $5 sequence, $6 signal event id or NULL, $7 reason or
// NULL), its signal not raised yet. It returns a row only to the first
// inserter.
const insertChainStateSQL = `
INSERT INTO elitea_runtime.audit_export_chain_state
    (stream, partition_key, status, since_epoch, broken_since_sequence, detected_at, signal_event_id, reason)
VALUES ($1, $2, $3, $4, $5, clock_timestamp(), $6, $7)
ON CONFLICT (stream, partition_key, status, since_epoch, broken_since_sequence) DO NOTHING
RETURNING detected_at`

// markRaisedSQL claims a break's signal ($1 stream, $2 partition, $3
// epoch, $4 sequence): the row lock makes one replica the raiser, and the
// row stays unraised unless the transaction that stored the signal commits.
const markRaisedSQL = `
UPDATE elitea_runtime.audit_export_chain_state
   SET signal_raised = true
 WHERE stream = $1 AND partition_key = $2 AND status = 'broken'
   AND since_epoch = $3 AND broken_since_sequence = $4 AND NOT signal_raised
RETURNING detected_at`

// record inserts a finding and, for the first inserter of a break, raises
// platform.chain_broken in the same transaction. A signal the ingester
// refuses (or no ingester) is logged and leaves the break recorded with its
// signal pending: the export goes on marking it, and raisePending raises
// the signal on a later batch, so a recorded break never stays silent.
func (c *chainChecker) record(ctx context.Context, f chainFinding) error {
	conn, err := c.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	b := securitysignal.ChainBreak{Stream: c.stream, Partition: f.key.partition, Epoch: f.key.epoch, Sequence: f.key.seq, Reason: f.reason}
	var eventID, reason *string
	if f.status == chainStateBroken {
		id := securitysignal.ChainBreakEventID(b)
		eventID, reason = &id, &f.reason
	}
	var detected time.Time
	err = tx.QueryRow(ctx, insertChainStateSQL, c.stream, f.key.partition, f.status, f.key.epoch, f.key.seq, eventID, reason).Scan(&detected)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another pass, sink or replica recorded it first
	}
	if err != nil {
		return err
	}
	if f.status == chainStateBroken {
		b.At = detected
		if c.raise(ctx, tx, b) {
			if _, err := tx.Exec(ctx, markRaisedSQL, c.stream, f.key.partition, f.key.epoch, f.key.seq); err != nil {
				return err
			}
		}
		c.logger.Error("auditexport: an export chain is broken; export continues and marks the partition",
			"stream", c.stream, "partition", f.key.partition, "epoch", f.key.epoch, "sequence", f.key.seq, "reason", f.reason)
	} else {
		c.logger.Warn("auditexport: an export chain cannot be verified from this position; its events are marked unverifiable",
			"stream", c.stream, "partition", f.key.partition, "epoch", f.key.epoch, "sequence", f.key.seq)
	}
	return tx.Commit(ctx)
}

// raise ingests the signal of b inside a savepoint, so a refused signal
// leaves the recorded break in place. It reports whether the signal is
// stored.
func (c *chainChecker) raise(ctx context.Context, tx pgx.Tx, b securitysignal.ChainBreak) bool {
	if c.check.Signal == nil {
		c.logger.Error("auditexport: platform.chain_broken pending: the signal ingester is not installed",
			"stream", b.Stream, "partition", b.Partition, "sequence", b.Sequence)
		return false
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		c.logger.Error("auditexport: platform.chain_broken pending", "stream", b.Stream, "err", err)
		return false
	}
	if err := c.check.Signal(ctx, sp, b); err != nil {
		_ = sp.Rollback(ctx)
		c.logger.Error("auditexport: platform.chain_broken pending", "stream", b.Stream,
			"partition", b.Partition, "sequence", b.Sequence, "err", err)
		return false
	}
	if err := sp.Commit(ctx); err != nil {
		c.logger.Error("auditexport: platform.chain_broken pending", "stream", b.Stream, "err", err)
		return false
	}
	return true
}

// raisePending raises the signal of each recorded break whose signal was
// never stored (the ingester refused it, or was not installed). The event
// id is that of the first attempt, so a signal stored twice is one ledger
// row. A failure is logged and retried on a later batch; it never stops
// the export. Without a signaller there is nothing to retry with.
func (c *chainChecker) raisePending(ctx context.Context, pending []chainFinding) {
	if c.check.Signal == nil {
		return
	}
	for _, f := range pending {
		if err := c.raiseOne(ctx, f); err != nil {
			c.logger.Error("auditexport: platform.chain_broken pending", "stream", c.stream,
				"partition", f.key.partition, "sequence", f.key.seq, "err", err)
		}
	}
}

// raiseOne claims, raises and marks one pending signal in one transaction;
// the claim is rolled back unless the signal is stored.
func (c *chainChecker) raiseOne(ctx context.Context, f chainFinding) error {
	conn, err := c.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var detected time.Time
	err = tx.QueryRow(ctx, markRaisedSQL, c.stream, f.key.partition, f.key.epoch, f.key.seq).Scan(&detected)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another replica raised it
	}
	if err != nil {
		return err
	}
	b := securitysignal.ChainBreak{
		Stream: c.stream, Partition: f.key.partition, Epoch: f.key.epoch,
		Sequence: f.key.seq, Reason: f.reason, At: detected,
	}
	if !c.raise(ctx, tx, b) {
		return errChainSignalPending
	}
	return tx.Commit(ctx)
}

var errChainSignalPending = errors.New("the signal was not stored; retried on a later batch")

// checkChain runs the stream's chain check on a batch read from position
// from, with the cursor's last chain values as the anchor.
func (r *AuditEventsRelay) checkChain(
	ctx context.Context, events []Event, positions []position, partition string,
	from position, chainSeq *int64, chainHash []byte,
) error {
	if r.chain == nil {
		return nil
	}
	var epochs []int64
	if r.chain.src.epochs {
		// A chain-ordered position is (epoch, partition_seq).
		epochs = make([]int64, len(positions))
		for i, p := range positions {
			epochs[i] = p.txid
		}
	}
	var anchor chainAnchor
	if r.chain.src.cursorAnchor && chainSeq != nil && len(chainHash) == len(securityaudit.ZeroHash) {
		key := chainKey{partition: r.spec.chainPartition, seq: *chainSeq}
		switch {
		case r.spec.partitioned:
			key.partition = partition
		case r.spec.stream == StreamAdminAudit:
			// The chain the cursor's values are in: "0" or, after the
			// switch, the chain it is closed to.
			key.partition = adminChainPartition(ctx, r.db, chainSeq, chainHash)
		}
		if r.chain.src.epochs {
			key.epoch = from.txid
		}
		anchor = chainAnchor{ok: true, key: key, hash: chainHash}
	}
	return r.chain.Check(ctx, events, epochs, anchor)
}

// lastChainValues are the chain values a cursor records with its position:
// nil keeps the old ones.
type lastChainValues struct {
	seq  *int64
	hash []byte
}

// lastChain is the chain values of the last settled event, on a stream
// whose cursor covers one chain.
func (r *AuditEventsRelay) lastChain(settled []Event) lastChainValues {
	if r.chain == nil || !r.chain.src.cursorAnchor || len(settled) == 0 {
		return lastChainValues{}
	}
	last := settled[len(settled)-1].Chain
	if last == nil || last.Sequence < 1 {
		return lastChainValues{}
	}
	hash, err := hex.DecodeString(last.Hash)
	if err != nil || len(hash) != len(securityaudit.ZeroHash) {
		return lastChainValues{}
	}
	seq := last.Sequence
	return lastChainValues{seq: &seq, hash: hash}
}
