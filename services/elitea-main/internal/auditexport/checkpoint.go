package auditexport

// Signed chain checkpoints (ADR-0058 decision 6 "Gap detection at the
// receiver", story E4.8b, issue 2663).
//
// Once an hour the export sends, to each sink, a chain.checkpoint event for
// every chain partition that changed since that sink's last checkpoint of
// it: the partition's head (hash and length), its chain status, and the
// sink's delivery_seq high-water mark for the partition, signed with the
// checkpoint key (the mounted Ed25519 signing key of decision 7, through
// keys.Signer; the key is never in the database and never read here). The
// checkpoint takes the sink's next delivery_seq like any event, so a
// receiver that holds the public keys finds, from delivery_seq and the
// checkpoints alone:
//
//   - a withheld range: a gap in delivery_seq;
//   - a truncated tail: the last event it holds of a partition is below the
//     delivery_seq_high a later checkpoint of that partition vouches for;
//   - a forged checkpoint: the signature does not verify.
//
// tools/audit-export-verify/verify.mjs is that receiver-side check.
//
// # The signed bytes
//
// CheckpointMessage: the domain label, then these fields in this order, each
// as a 4-byte big-endian length and its UTF-8 bytes (an absent field is
// length 0): source, partition, epoch, head_hash, length, delivery_seq_high,
// chain_status, the checkpoint's own delivery_seq, time, key_id. Numbers are
// decimal ASCII. The golden vector is
// libs/jsonschema/audit/v2/fixtures/chain_checkpoint_signature.golden.json;
// the Go test and the script's test both read it.
//
// # What each sink gets
//
// A platform sink gets a chain checkpoint of every partition of the streams
// it receives. A project sink (origin project, E4.13) gets the checkpoints
// of its own project's partitions only, and for the one global admin_audit
// partition a signed delivery checkpoint: delivery_seq_high, no head_hash and
// no length. A filter never removes a checkpoint (Filter.Admits).

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// CheckpointDomain is the domain label that starts every checkpoint's
// signed bytes, so a checkpoint signature can never be read as an epoch link
// or a reference signature made with the same key.
const CheckpointDomain = "elitea.audit.v1/chain.checkpoint"

// CheckpointActorID is the actor id of a checkpoint: the export of Main.
const CheckpointActorID = "elitea-main"

// CheckpointSigner signs checkpoints: keys.Set.Signer(). Sign returns an
// error wrapping keys.ErrKeyMissing while the signing key is missing or
// invalid; checkpoints are then off.
type CheckpointSigner interface {
	Sign(message []byte) (keys.Signature, error)
	PublicKeys() ([]keys.PublicKey, error)
}

// CheckpointDetails are the details of a chain.checkpoint event. Optional
// fields are omitted when absent, never null: epoch off the signal ledger,
// head_hash and length on a delivery checkpoint, delivery_seq_high on the
// security_audit stream, whose events carry no delivery_seq.
type CheckpointDetails struct {
	Partition       string `json:"partition"`
	Epoch           *int64 `json:"epoch,omitempty"`
	HeadHash        string `json:"head_hash,omitempty"`
	Length          *int64 `json:"length,omitempty"`
	DeliverySeqHigh *int64 `json:"delivery_seq_high,omitempty"`
	ChainStatus     string `json:"chain_status,omitempty"`
	KeyID           string `json:"key_id"`
	Signature       string `json:"signature"`
}

// checkpointNamespace derives checkpoint event ids: one id per sink and
// delivery_seq, so a re-send of the same checkpoint keeps its id.
var checkpointNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:elitea:audit:chain.checkpoint"))

// CheckpointMessage is the byte string a checkpoint's signature covers.
// e.Details must be the checkpoint's CheckpointDetails (its key_id is
// covered; its signature is not).
func CheckpointMessage(e Event, d CheckpointDetails) []byte {
	var seq string
	if e.DeliverySeq != nil {
		seq = strconv.FormatInt(*e.DeliverySeq, 10)
	}
	fields := []string{
		CheckpointDomain,
		string(e.Source),
		d.Partition,
		optionalInt(d.Epoch),
		d.HeadHash,
		optionalInt(d.Length),
		optionalInt(d.DeliverySeqHigh),
		d.ChainStatus,
		seq,
		e.Time,
		d.KeyID,
	}
	size := 0
	for _, f := range fields {
		size += 4 + len(f)
	}
	out := make([]byte, 0, size)
	for _, f := range fields {
		out = binary.BigEndian.AppendUint32(out, uint32(len(f)))
		out = append(out, f...)
	}
	return out
}

func optionalInt(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

// checkpointHead is one partition's state at a checkpoint.
type checkpointHead struct {
	partition string
	epoch     *int64
	length    *int64
	headHash  []byte
	high      *int64
	projectID *objectids.ProjectID
	status    string
}

// buildCheckpoint makes the signed chain.checkpoint event of one partition
// for one sink, stamped with delivery_seq seq.
func buildCheckpoint(signer CheckpointSigner, source Source, sinkID string, seq int64, at time.Time, h checkpointHead) (Event, error) {
	if signer == nil {
		return Event{}, keys.ErrKeyMissing
	}
	e := Event{
		Schema:      SchemaVersion,
		EventID:     uuid.NewSHA1(checkpointNamespace, []byte(sinkID+":"+strconv.FormatInt(seq, 10))).String(),
		Time:        at.UTC().Format(time.RFC3339Nano),
		Source:      source,
		EventType:   EventTypeCheckpoint,
		DeliverySeq: &seq,
		Tenant:      Tenant{ProjectID: h.projectID},
		Actor:       Actor{Type: "system", ID: CheckpointActorID},
		Action:      EventTypeCheckpoint,
		Outcome:     OutcomeSuccess,
		ref:         string(source) + ":checkpoint:" + h.partition + ":" + strconv.FormatInt(seq, 10),
	}
	d := CheckpointDetails{
		Partition: h.partition, Epoch: h.epoch, Length: h.length, DeliverySeqHigh: h.high, ChainStatus: h.status,
	}
	if len(h.headHash) > 0 {
		d.HeadHash = hex.EncodeToString(h.headHash)
	}
	// The key id is covered by the signature, so it is taken from the key
	// that signs: sign once to learn it, then sign the message that names it.
	probe, err := signer.Sign(CheckpointMessage(e, d))
	if err != nil {
		return Event{}, err
	}
	d.KeyID = probe.KeyID
	sig, err := signer.Sign(CheckpointMessage(e, d))
	if err != nil {
		return Event{}, err
	}
	if sig.KeyID != d.KeyID {
		// The key rotated between the two calls: sign once more under the
		// key that is now current.
		d.KeyID = sig.KeyID
		if sig, err = signer.Sign(CheckpointMessage(e, d)); err != nil {
			return Event{}, err
		}
		if sig.KeyID != d.KeyID {
			return Event{}, errors.New("the checkpoint key changed while signing")
		}
	}
	d.Signature = base64.StdEncoding.EncodeToString(sig.Bytes)
	e.Details = d
	return e, nil
}

// VerifyCheckpoint checks a checkpoint's signature against the published
// public keys (both keys of a rotation verify). It is what the receiver's
// script does, in Go, for the golden vector test.
func VerifyCheckpoint(publicKeys []keys.PublicKey, e Event, d CheckpointDetails) error {
	sig, err := base64.StdEncoding.DecodeString(d.Signature)
	if err != nil {
		return keys.ErrBadSignature
	}
	signed := d
	signed.Signature = ""
	return keys.Verify(publicKeys, CheckpointMessage(e, signed), keys.Signature{KeyID: d.KeyID, Bytes: sig})
}

// checkpointSources maps each relay stream to the envelope source its
// checkpoints carry: the source of the chain they describe.
var checkpointSources = map[string]Source{
	StreamAdminAudit:      SourceAdminAudit,
	StreamRunSteps:        SourceRunStep,
	StreamSecuritySignals: SourceSecuritySignal,
	StreamSecurityAudit:   SourceSecurityAudit,
}

// checkpointDropped is a reported loss of checkpoints: the signing key was
// missing, so the sinks got none.
type checkpointDropped struct {
	first, last time.Time
	count       int64
	raised      bool
}

// CheckpointDropSignaller raises platform.signal_dropped for checkpoints of
// a stream that were not sent because the signing key is missing
// (securitysignal.Ingester.IngestCheckpointsDropped), in the transaction
// the relay opens for it. An error leaves the episode to the next pass.
type CheckpointDropSignaller func(ctx context.Context, tx pgx.Tx, stream string, count int64, first, last time.Time) error

// DefaultCheckpointInterval is how often a relay checkpoints its stream.
const DefaultCheckpointInterval = time.Hour

// checkpointPartitionSQL lists, for one stream and one operator sink, every
// position with something delivered, the sink's counter, its chain values,
// the chain status of the partition, and what the last checkpoint vouched
// for ($1 stream, $2 sink name).
var checkpointPartitionSQL = `
SELECT c.sink_id::text, k.delivery_seq_next, c.partition_key, c.delivery_seq,
       c.last_chain_sequence, c.last_chain_hash,
       s.status, s.broken_since_sequence, ` + sinkScopeColumns + `,
       p.delivery_seq_high, p.length, coalesce(p.chain_status, ''), p.checkpoint_at,
       CASE WHEN c.stream = 'admin_audit' AND c.partition_key = '' THEN
            ` + adminChainPartitionExpr("c.last_chain_sequence", "c.last_chain_hash") + ` ELSE '' END
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
  LEFT JOIN LATERAL (
        -- One status per partition: an open break wins over an
        -- unverifiable position, then the earliest (the events carry the
        -- same one). A re-anchored break (E4.15a) stops marking the head
        -- only once the head is past the acknowledged position: up to it
        -- the events still carry the status, and so does the checkpoint.
        -- The position's epoch is last_txid on the signal stream; the
        -- other streams have one epoch (the acknowledgement's own).
        SELECT st.status, st.broken_since_sequence
          FROM elitea_runtime.audit_export_chain_state st
         WHERE st.stream = c.stream
           AND st.partition_key = CASE WHEN c.partition_key = '' THEN
                 ` + adminChainPartitionExpr("c.last_chain_sequence", "c.last_chain_hash") + ` ELSE c.partition_key END
           AND (st.status <> 'broken' OR st.acknowledged_at_sequence IS NULL
                OR (CASE WHEN c.stream = 'security_signal' THEN c.last_txid ELSE st.acknowledged_at_epoch END,
                    coalesce(c.last_chain_sequence, 0))
                   <= (st.acknowledged_at_epoch, st.acknowledged_at_sequence))
         ORDER BY st.status = 'broken' DESC, st.since_epoch, st.broken_since_sequence
         LIMIT 1) s ON true
  LEFT JOIN elitea_runtime.audit_export_checkpoints p
         ON p.stream = c.stream AND p.sink_id = c.sink_id AND p.partition_key = c.partition_key
 WHERE c.stream = $1 AND k.name = $2 AND c.delivery_seq > 0 AND ` + ownPartitionSQL + `
 ORDER BY c.partition_key`

// recordCheckpointSQL upserts what one checkpoint vouched for ($1 stream,
// $2 sink id, $3 partition, $4 delivery_seq_high, $5 length, $6 head hash,
// $7 chain status, $8 the checkpoint's own delivery_seq).
const recordCheckpointSQL = `
INSERT INTO elitea_runtime.audit_export_checkpoints
       (stream, sink_id, partition_key, delivery_seq_high, length, head_hash, chain_status, delivery_seq, checkpoint_at)
VALUES ($1, $2::uuid, $3, $4, $5, $6, nullif($7, ''), $8, clock_timestamp())
ON CONFLICT (stream, sink_id, partition_key) DO UPDATE
   SET delivery_seq_high = EXCLUDED.delivery_seq_high, length = EXCLUDED.length, head_hash = EXCLUDED.head_hash,
       chain_status = EXCLUDED.chain_status, delivery_seq = EXCLUDED.delivery_seq,
       checkpoint_at = EXCLUDED.checkpoint_at`

// checkpointDue reports whether the relay's checkpoint pass should run now.
func (r *AuditEventsRelay) checkpointDue(now time.Time) bool {
	if r.cfg.CheckpointInterval < 0 || r.cfg.Chain.Signer == nil && r.cfg.Chain.Dropped == nil {
		return false
	}
	return r.lastCheckpoint.IsZero() || now.Sub(r.lastCheckpoint) >= r.cfg.CheckpointInterval
}

// Checkpoint sends each sink a signed chain.checkpoint for every partition of
// the relay's stream that changed since that sink's last checkpoint of it.
// It runs under the relay lock (one leader per stream), and per sink under
// the sink lock, so a checkpoint's delivery_seq values never interleave
// with a batch's. It returns the number of checkpoints sent. A missing
// signing key sends none and reports the loss (platform.signal_dropped,
// once per episode); export of the events goes on.
func (r *AuditEventsRelay) Checkpoint(ctx context.Context) (int, error) {
	return r.checkpoint(ctx, nil)
}

// retryCheckpoints runs the checkpoint pass again for the sinks the last one
// skipped as busy, and only for them: a sink already served this interval
// is not sent another checkpoint.
func (r *AuditEventsRelay) retryCheckpoints(ctx context.Context) (int, error) {
	if len(r.checkpointRetry) == 0 {
		return 0, nil
	}
	return r.checkpoint(ctx, r.checkpointRetry)
}

// checkpoint is Checkpoint for every sink (only nil) or for the sinks only
// names. The sinks it skips as busy are kept in checkpointRetry.
func (r *AuditEventsRelay) checkpoint(ctx context.Context, only map[string]bool) (int, error) {
	ok, err := r.holdLock(ctx)
	if err != nil || !ok {
		return 0, err
	}
	source, known := checkpointSources[r.spec.stream]
	if !known {
		return 0, nil
	}
	sinks, err := r.passSinks(ctx)
	if err != nil {
		return 0, err
	}
	sent := 0
	var firstErr error
	var retry map[string]bool
	for _, sink := range sinks {
		if only != nil && !only[sink.Name()] {
			continue
		}
		n, err := r.checkpointSink(ctx, sink, source)
		sent += n
		switch {
		case sinkBusy(err):
			// Another pass holds the sink: its checkpoint is due again on
			// the next tick, not after a whole interval.
			if retry == nil {
				retry = map[string]bool{}
			}
			retry[sink.Name()] = true
		case sinkWentAway(err):
		case err != nil && firstErr == nil:
			firstErr = fmt.Errorf("sink %s: %w", sink.Name(), err)
		}
	}
	r.checkpointRetry = retry
	return sent, firstErr
}

func (r *AuditEventsRelay) checkpointSink(ctx context.Context, sink Sink, source Source) (int, error) {
	unlock, err := r.lockSink(ctx, sink.Name())
	if err != nil {
		return 0, err
	}
	defer unlock()
	ended, err := r.endedPartitions(ctx, sink.Name())
	if err != nil {
		return 0, err
	}
	rows, err := r.db.Query(ctx, checkpointPartitionSQL, r.spec.stream, sink.Name())
	if err != nil {
		return 0, fmt.Errorf("read checkpoint positions: %w", err)
	}
	type due = recordCheckpoint
	var (
		sinkID  string
		counter int64
		todo    []due
	)
	for rows.Next() {
		var (
			position, stateStatus, lastStatus string
			high                              int64
			chainSeq, stateSince, lastHigh    *int64
			lastLength                        *int64
			chainHash                         []byte
			lastAt                            *time.Time
			status                            *string
			scope                             SinkScope
			chainPart                         string
		)
		if err := rows.Scan(&sinkID, &counter, &position, &high, &chainSeq, &chainHash, &status, &stateSince,
			&scope.Origin, &scope.ProjectID, &lastHigh, &lastLength, &lastStatus, &lastAt, &chainPart); err != nil {
			rows.Close()
			return 0, err
		}
		if r.spec.partitioned && position == "" {
			continue // the sink's start on a partitioned stream, not a chain
		}
		if lastStatus == ChainStatusDeleted && ended[position] {
			// The partition's chain ended with its final checkpoint (E0.16b)
			// and its project is still deleted. A project created again
			// with the id continues the chain: it is checkpointed again,
			// and that checkpoint replaces the "deleted" one.
			continue
		}
		if status != nil && stateSince != nil {
			stateStatus = ChainStatusBrokenSince
			if *status == "unverifiable" {
				stateStatus = ChainStatusUnverifiableSince
			}
			stateStatus += strconv.FormatInt(*stateSince, 10)
		}
		h := checkpointHead{partition: checkpointPartition(r.spec.stream, position, chainPart), status: stateStatus}
		hv := high
		h.high = &hv
		if chainSeq != nil && len(chainHash) > 0 {
			h.length, h.headHash = chainSeq, chainHash
		}
		if project := scope.Project(); project != 0 {
			h = projectSinkHead(h, r.spec.partitioned, project)
		}
		// The status compared is the one the checkpoint carries: a project
		// sink's delivery checkpoint of a global chain has none
		// (projectSinkHead), so the chain's state never makes it due.
		unchanged := lastHigh != nil && *lastHigh == high && lastStatus == h.status &&
			((lastLength == nil) == (h.length == nil)) && (lastLength == nil || *lastLength == *h.length)
		// A checkpoint younger than half the interval (a restart, or a
		// replica that took the lead) is not repeated.
		recent := lastAt != nil && time.Since(*lastAt) < r.cfg.CheckpointInterval/2
		if unchanged || recent {
			continue
		}
		todo = append(todo, due{position: position, head: h})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(todo) == 0 {
		return 0, nil
	}
	now := time.Now()
	events := make([]Event, 0, len(todo))
	for i, d := range todo {
		e, err := buildCheckpoint(r.cfg.Chain.Signer, source, sinkID, counter+int64(i)+1, now, d.head)
		if err != nil {
			if errors.Is(err, keys.ErrKeyMissing) {
				r.checkpointsDropped(ctx, int64(len(todo)), now)
				return 0, nil
			}
			return 0, fmt.Errorf("sign checkpoint: %w", err)
		}
		events = append(events, e)
	}
	r.checkpointKeyBack()
	sendCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	sendErr := sink.Send(withSinkAckHold(sendCtx, r.db, sinkID), events)
	cancel()
	// What the sink settled (all, a leading part, or none) is recorded
	// before anything else can take a delivery_seq value: the sink lock is
	// held throughout, so no batch of this sink runs in between. A record
	// that fails is retried here, still under the lock: once a checkpoint
	// is out, its values must not be handed to another event. If every
	// attempt fails the next pass re-reads the counter, and a value can
	// repeat at the receiver; the receiver's script reports a repeated
	// delivery_seq.
	settled := settledCount(sendErr, len(events))
	if isHeld(sendErr) {
		// Held for an indexer acknowledgement or a back-off, not failed: the next
		// checkpoint pass sends what is left.
		sendErr = nil
	}
	if settled == 0 {
		if sendErr == nil {
			return 0, nil
		}
		return 0, fmt.Errorf("send checkpoints: %w", sendErr)
	}
	var recordErr error
	for attempt := range checkpointRecordAttempts {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
		}
		if recordErr = r.recordCheckpoints(context.WithoutCancel(ctx), sinkID, counter, todo[:settled]); recordErr == nil ||
			errors.Is(recordErr, errSeqMoved) {
			break
		}
	}
	if recordErr != nil {
		return 0, fmt.Errorf("record checkpoints: %w", recordErr)
	}
	if sendErr != nil {
		return settled, fmt.Errorf("send checkpoints: %w", sendErr)
	}
	return settled, nil
}

// checkpointRecordAttempts bounds the retries of a checkpoint record.
const checkpointRecordAttempts = 3

// recordCheckpoint is one partition a sent checkpoint vouched for.
type recordCheckpoint = struct {
	position string
	head     checkpointHead
}

// recordCheckpoints advances the sink's counter past the settled
// checkpoints and stores what each vouched for, in one transaction, if the
// counter is still the one their values were taken from.
func (r *AuditEventsRelay) recordCheckpoints(ctx context.Context, sinkID string, counter int64, settled []recordCheckpoint) error {
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var current int64
	if err := tx.QueryRow(ctx, lockSinkCounterSQL, sinkID).Scan(&current); err != nil {
		return err
	}
	if current != counter {
		// Another writer took values under us: only possible when a sink
		// lock session was lost mid-send.
		return errSeqMoved
	}
	for i, d := range settled {
		var length *int64
		var hash []byte
		if d.head.length != nil {
			length, hash = d.head.length, d.head.headHash
		}
		if _, err := tx.Exec(ctx, recordCheckpointSQL, r.spec.stream, sinkID, d.position, *d.head.high, length, hash,
			d.head.status, counter+int64(i)+1); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, advanceCounterSQL, sinkID, counter+int64(len(settled))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// projectSinkHead is what a project sink's checkpoint of h says (E4.13a,
// ADR-0058 section 6). On a partitioned stream the position is the
// project's own partition, and the checkpoint is its chain checkpoint. A
// stream of one position (admin_audit, the one global chain "0"; run_steps,
// every run's chain) describes every project: the project sink gets a
// delivery checkpoint with only its delivery_seq high-water mark, no head
// hash, no length and no chain status of the global chain. Either way the
// checkpoint names the sink's project as its tenant.
func projectSinkHead(h checkpointHead, partitioned bool, project int64) checkpointHead {
	if !partitioned {
		h.length, h.headHash, h.status = nil, nil, ""
	}
	if project > 0 {
		p := objectids.ProjectIDFromInt64(project)
		h.projectID = &p
	}
	return h
}

// checkpointPartition is the chain partition a position's checkpoint names:
// admin_audit's one position covers the chain its cursor's last values are in
// (chainPart: "0", or after the switch the chain "0" is closed to; the length
// and head hash of the checkpoint are those chain's); run_steps' one
// position covers every run's chain, so its checkpoint is a delivery
// checkpoint of the whole stream, "*"; a partitioned stream's position is
// its chain partition.
func checkpointPartition(stream, position, chainPart string) string {
	if position != "" {
		return position
	}
	if stream == StreamAdminAudit {
		if chainPart == "" {
			return "0"
		}
		return chainPart
	}
	return "*"
}

// checkpointsDropped counts checkpoints not sent for want of the signing key
// and raises platform.signal_dropped once per episode.
func (r *AuditEventsRelay) checkpointsDropped(ctx context.Context, n int64, at time.Time) {
	r.mu.Lock()
	d := &r.dropped
	if d.count == 0 {
		d.first = at
	}
	d.count += n
	d.last = at
	raise := !d.raised
	count, first, last := d.count, d.first, d.last
	r.mu.Unlock()
	r.cfg.Logger.Warn("auditexport: the checkpoint signing key is missing; no chain checkpoint sent",
		"stream", r.spec.stream, "dropped", n)
	if !raise || r.cfg.Chain.Dropped == nil {
		return
	}
	conn, err := r.db.Acquire(ctx)
	if err == nil {
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return r.cfg.Chain.Dropped(ctx, tx, r.spec.stream, count, first, last)
		})
		conn.Release()
	}
	if err != nil {
		r.cfg.Logger.Warn("auditexport: could not raise platform.signal_dropped for the checkpoints", "err", err)
		return
	}
	r.mu.Lock()
	r.dropped.raised = true
	r.mu.Unlock()
}

// checkpointKeyBack ends a missing-key episode: the next one raises again.
func (r *AuditEventsRelay) checkpointKeyBack() {
	r.mu.Lock()
	r.dropped = checkpointDropped{}
	r.mu.Unlock()
}
