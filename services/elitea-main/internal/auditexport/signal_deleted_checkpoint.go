package auditexport

// The final checkpoint of a deleted project's signal partition (ADR-0058
// decision 7 "Project deletion"; story E0.16b, issue 2642).
//
// When a project is deleted, the scheduler removes its signal partition
// (E0.16a). Before that, each enabled sink that received signals of the
// partition gets one last signed chain.checkpoint with chain_status
// "deleted", once its position has every signal of the partition (the
// chain's epoch links are never exported). The receiver then knows the chain
// ended because the project was deleted, not because the export stopped.
// The checkpoint is recorded in elitea_runtime.audit_export_checkpoints
// with chain_status 'deleted'; the scheduler's project-deletion pass waits
// for that row from every such sink, within the export grace
// (elitea-scheduler securitysignalretention/deleted_checkpoint.go).
//
// The signal relay sends them after each drain, under the relay lock and per
// sink under the sink lock, like the hourly checkpoints. The hourly pass
// never sends another checkpoint of a partition once its "deleted" one is
// recorded. A missing signing key sends none and is reported like any
// dropped checkpoint; the scheduler then deletes the partition after the
// grace and counts it as unconfirmed.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// ChainStatusDeleted is the chain_status of the final checkpoint of a
// deleted project's partition.
const ChainStatusDeleted = "deleted"

// deletedCheckpointsDueSQL lists, for one operator sink ($1 name), the
// positions of deleted projects' partitions with something delivered, every
// signal delivered, and no final checkpoint yet.
const deletedCheckpointsDueSQL = `
SELECT c.sink_id::text, k.delivery_seq_next, c.partition_key, c.delivery_seq,
       c.last_txid, c.last_chain_sequence, c.last_chain_hash
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = 'security_signal' AND k.name = $1 AND k.enabled
   AND c.partition_key <> '' AND c.delivery_seq > 0 AND ` + ownPartitionSQL + `
   AND elitea_runtime.security_signal_project_deleted(c.partition_key)
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals s
                    WHERE s.partition = c.partition_key AND s.signal_type <> 'chain.epoch_link'
                      AND (s.epoch, s.partition_seq) > (c.last_txid, c.last_id))
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_checkpoints p
                    WHERE p.stream = c.stream AND p.sink_id = c.sink_id AND p.partition_key = c.partition_key
                      AND p.chain_status = 'deleted')
 ORDER BY c.partition_key
 LIMIT 100`

// deletedCheckpointsPresentSQL tells a database with the project test
// (shared 0309) and the checkpoint table (0337) from one without.
const deletedCheckpointsPresentSQL = `SELECT to_regprocedure('elitea_runtime.security_signal_project_deleted(text)') IS NOT NULL
	AND to_regclass('elitea_runtime.audit_export_checkpoints') IS NOT NULL`

// endedPartitionsSQL lists the partitions of one operator sink ($1 name)
// whose last checkpoint is the final "deleted" one and whose project is
// still deleted.
const endedPartitionsSQL = `
SELECT p.partition_key
  FROM elitea_runtime.audit_export_checkpoints p
  JOIN elitea_runtime.audit_export_sinks k ON k.id = p.sink_id
 WHERE p.stream = 'security_signal' AND k.name = $1
   AND p.chain_status = 'deleted'
   AND elitea_runtime.security_signal_project_deleted(p.partition_key)`

// endedPartitions answers the signal partitions of sink whose chain ended
// with a final checkpoint while their project is still deleted: the hourly
// pass sends them nothing more. Other streams, and a database without the
// project test, have none.
func (r *AuditEventsRelay) endedPartitions(ctx context.Context, sink string) (map[string]bool, error) {
	if r.spec.stream != StreamSecuritySignals {
		return nil, nil
	}
	var present bool
	if err := r.db.QueryRow(ctx, deletedCheckpointsPresentSQL).Scan(&present); err != nil {
		return nil, fmt.Errorf("check the project deletion test: %w", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, endedPartitionsSQL, sink)
	if err != nil {
		return nil, fmt.Errorf("read the ended partitions: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the ended partitions: %w", err)
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out, nil
}

// DeletedCheckpoints sends the final checkpoints that are due, on the signal
// stream only. It returns the number sent.
func (r *AuditEventsRelay) DeletedCheckpoints(ctx context.Context) (int, error) {
	if r.spec.stream != StreamSecuritySignals {
		return 0, nil
	}
	ok, err := r.holdLock(ctx)
	if err != nil || !ok {
		return 0, err
	}
	var present bool
	if err := r.db.QueryRow(ctx, deletedCheckpointsPresentSQL).Scan(&present); err != nil {
		return 0, fmt.Errorf("check the project deletion test: %w", err)
	}
	if !present {
		return 0, nil
	}
	sinks, err := r.passSinks(ctx)
	if err != nil {
		return 0, err
	}
	sent := 0
	var errs []error
	for _, sink := range sinks {
		n, err := r.deletedCheckpointsFor(ctx, sink)
		sent += n
		if err != nil && !sinkBusy(err) && !sinkWentAway(err) {
			errs = append(errs, fmt.Errorf("sink %s: %w", sink.Name(), err))
		}
	}
	return sent, errors.Join(errs...)
}

func (r *AuditEventsRelay) deletedCheckpointsFor(ctx context.Context, sink Sink) (int, error) {
	unlock, err := r.lockSink(ctx, sink.Name())
	if err != nil {
		return 0, err
	}
	defer unlock()
	rows, err := r.db.Query(ctx, deletedCheckpointsDueSQL, sink.Name())
	if err != nil {
		return 0, fmt.Errorf("read deleted partitions: %w", err)
	}
	var (
		sinkID  string
		counter int64
		todo    []recordCheckpoint
	)
	for rows.Next() {
		var (
			position    string
			high, epoch int64
			chainSeq    *int64
			chainHash   []byte
		)
		if err := rows.Scan(&sinkID, &counter, &position, &high, &epoch, &chainSeq, &chainHash); err != nil {
			rows.Close()
			return 0, err
		}
		h := checkpointHead{partition: position, status: ChainStatusDeleted}
		hv, ev := high, epoch
		h.high, h.epoch = &hv, &ev
		if chainSeq != nil && len(chainHash) > 0 {
			h.length, h.headHash = chainSeq, chainHash
		}
		if id, err := strconv.ParseInt(position, 10, 64); err == nil && id > 0 {
			p := objectids.ProjectIDFromInt64(id)
			h.projectID = &p
		}
		todo = append(todo, recordCheckpoint{position: position, head: h})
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
		e, err := buildCheckpoint(r.cfg.Chain.Signer, SourceSecuritySignal, sinkID, counter+int64(i)+1, now, d.head)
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
	settled := settledCount(sendErr, len(events))
	if isHeld(sendErr) {
		// Held for an indexer acknowledgement or a back-off, not failed: the next pass
		// sends what is left.
		sendErr = nil
	}
	if settled == 0 {
		if sendErr == nil {
			return 0, nil
		}
		return 0, fmt.Errorf("send final checkpoints: %w", sendErr)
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
		return 0, fmt.Errorf("record final checkpoints: %w", recordErr)
	}
	if sendErr != nil {
		return settled, fmt.Errorf("send final checkpoints: %w", sendErr)
	}
	return settled, nil
}
