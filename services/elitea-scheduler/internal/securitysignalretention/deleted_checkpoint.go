package securitysignalretention

// The final checkpoint before a deleted project's partition goes (ADR-0058
// decision 7 "Project deletion" and section 6 checkpoints; story E0.16b,
// issue 2642).
//
// Elitea-main's signal export relay sends each enabled sink that received
// signals of a deleted project's partition one last signed chain.checkpoint
// with chain_status "deleted", once the sink's position reached the
// partition's head, and records it in elitea_runtime.audit_export_checkpoints
// (shared 0337, chain_status = 'deleted'). A receiver then knows the chain
// ended by deletion, not by a cut-off export.
//
// The project-deletion pass waits for it: a partition with an enabled sink
// that has a position with something delivered (delivery_seq > 0) and no
// "deleted" checkpoint is held, whole, until the export grace after the
// deletion (the same grace as the expiry wait of E4.9, export_wait.go).
// After the grace it is deleted anyway, and the partition is counted once
// per process in elitea_security_signal_partition_delete_unconfirmed_total:
// the sink never confirmed the end of that chain. A database without the
// checkpoint table keeps the old behaviour.
//
// Project sinks (E4.1b, #2400) do not deliver signals yet; only operator
// sinks hold.

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"
)

// deletedCheckpointPresentSQL tells a database with the checkpoint table
// (shared 0337) from one without.
const deletedCheckpointPresentSQL = `SELECT to_regclass('elitea_runtime.audit_export_checkpoints') IS NOT NULL`

// unconfirmedSinksSQL counts the enabled sinks with something delivered in
// partition $1 and no "deleted" checkpoint of it.
const unconfirmedSinksSQL = `
SELECT count(*)
  FROM elitea_runtime.audit_export_cursors AS c
  JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
 WHERE c.stream = 'security_signal' AND c.partition_key = $1 AND c.delivery_seq > 0
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_checkpoints AS p
                    WHERE p.stream = c.stream AND p.sink_id = c.sink_id
                      AND p.partition_key = c.partition_key AND p.chain_status = 'deleted')`

// deletedCheckpointWait reports whether the partition is held for a final
// checkpoint: true while an enabled sink lacks one and the grace after
// deletedAt has not ended. Past the grace it counts the partition (once per
// process) and returns false.
func (s *Sweeper) deletedCheckpointWait(ctx context.Context, partition string, deletedAt time.Time) (bool, error) {
	var present bool
	if err := s.store.QueryRow(ctx, deletedCheckpointPresentSQL).Scan(&present); err != nil {
		return false, fmt.Errorf("check the checkpoint table: %w", err)
	}
	if !present {
		return false, nil
	}
	var unconfirmed int64
	if err := s.store.QueryRow(ctx, unconfirmedSinksSQL, partition).Scan(&unconfirmed); err != nil {
		return false, fmt.Errorf("read the final checkpoints of partition %s: %w", partition, err)
	}
	if unconfirmed == 0 {
		return false, nil
	}
	if s.now().UTC().Before(deletedAt.Add(s.cfg.ExportGrace)) {
		return true, nil
	}
	if unconfirmedPartitions.add(partition) {
		s.logger.Warn("security signal retention: deleting a deleted project's partition without a final checkpoint at every sink; the export grace ended",
			"partition", partition, "sinks_unconfirmed", unconfirmed)
	}
	return false, nil
}

// MetricFamilies are the families WriteMetricsText writes, name to type,
// pinned by the scheduler's metrics golden test.
var MetricFamilies = map[string]string{
	"elitea_security_signal_partition_delete_unconfirmed_total": "counter",
}

// unconfirmedPartitions counts the partitions deleted past the grace without
// a final checkpoint at every enabled sink, each once per process.
var unconfirmedPartitions = &partitionCounter{seen: map[string]bool{}}

type partitionCounter struct {
	mu   sync.Mutex
	seen map[string]bool
	n    int64
}

// add counts partition once; it reports whether it was new.
func (c *partitionCounter) add(partition string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[partition] {
		return false
	}
	c.seen[partition] = true
	c.n++
	return true
}

func (c *partitionCounter) value() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// WriteMetricsText writes the families of this package in the Prometheus
// text format. The counter is written from 0, so the first increase pages.
func WriteMetricsText(w io.Writer) {
	_, _ = io.WriteString(w, "# HELP elitea_security_signal_partition_delete_unconfirmed_total Deleted projects' signal partitions removed after the export grace without a final checkpoint at every enabled sink.\n")
	_, _ = io.WriteString(w, "# TYPE elitea_security_signal_partition_delete_unconfirmed_total counter\n")
	_, _ = io.WriteString(w, "elitea_security_signal_partition_delete_unconfirmed_total "+strconv.FormatInt(unconfirmedPartitions.value(), 10)+"\n")
}
