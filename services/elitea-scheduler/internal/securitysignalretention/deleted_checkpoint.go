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
// After the grace it is deleted anyway, and the partition is counted in
// elitea_security_signal_partition_delete_unconfirmed_total when its
// deletion completes (its chain head goes, which happens once per
// partition, whatever the number of passes or restarts): the sink never
// confirmed the end of that chain. A database without the checkpoint table
// keeps the old behaviour.
//
// Operator sinks and project sinks hold. A deleted project's own project
// sinks (E4.13a, #2400) receive its final checkpoint like any sink, and
// elitea-main deletes them once it is out, or once the partition is gone
// after the grace (auditexport.DeleteGoneProjectSinks); another project's
// sink never has a position in the partition. While the platform setting
// project_sinks_enabled is off no relay serves a project sink, so
// elitea-main deletes a deleted project's sinks at once (their positions
// cascade): the partition is not held for them and not counted
// unconfirmed, and this package need not read the setting.

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"time"
)

// deletedCheckpointPresentSQL tells a database with the checkpoint table
// (shared 0337) from one without.
const deletedCheckpointPresentSQL = `SELECT to_regclass('elitea_runtime.audit_export_checkpoints') IS NOT NULL`

// unconfirmedSinksSQL counts the enabled operator and project sinks with
// something delivered in partition $1 and no "deleted" checkpoint of it.
const unconfirmedSinksSQL = `
SELECT count(*)
  FROM elitea_runtime.audit_export_cursors AS c
  JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled AND k.origin IN ('operator', 'project')
 WHERE c.stream = 'security_signal' AND c.partition_key = $1 AND c.delivery_seq > 0
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_checkpoints AS p
                    WHERE p.stream = c.stream AND p.sink_id = c.sink_id
                      AND p.partition_key = c.partition_key AND p.chain_status = 'deleted')`

// deletedCheckpointWait reports whether the partition is held for a final
// checkpoint (held: an enabled operator or project sink lacks one and the grace after
// deletedAt has not ended) and whether it goes unconfirmed (past the grace,
// a sink still lacks one). The caller counts an unconfirmed partition when
// its deletion completes.
func (s *Sweeper) deletedCheckpointWait(ctx context.Context, partition string, deletedAt time.Time) (held, unconfirmed bool, err error) {
	var present bool
	if err := s.store.QueryRow(ctx, deletedCheckpointPresentSQL).Scan(&present); err != nil {
		return false, false, fmt.Errorf("check the checkpoint table: %w", err)
	}
	if !present {
		return false, false, nil
	}
	var sinks int64
	if err := s.store.QueryRow(ctx, unconfirmedSinksSQL, partition).Scan(&sinks); err != nil {
		return false, false, fmt.Errorf("read the final checkpoints of partition %s: %w", partition, err)
	}
	if sinks == 0 {
		return false, false, nil
	}
	if s.now().UTC().Before(deletedAt.Add(s.cfg.ExportGrace)) {
		return true, false, nil
	}
	s.logger.Warn("security signal retention: deleting a deleted project's partition without a final checkpoint at every sink; the export grace ended",
		"partition", partition, "sinks_unconfirmed", sinks)
	return false, true, nil
}

// MetricFamilies are the families WriteMetricsText writes, name to type,
// pinned by the scheduler's metrics golden test.
var MetricFamilies = map[string]string{
	"elitea_security_signal_partition_delete_unconfirmed_total": "counter",
}

// unconfirmedPartitions counts the partitions whose deletion completed past
// the grace without a final checkpoint at every enabled operator or project sink. A
// partition's deletion completes once (its chain head goes), so no
// per-partition memory is kept; a restart resets the counter to 0, which a
// Prometheus increase() reads as a reset, not as new deletions.
var unconfirmedPartitions atomic.Int64

// WriteMetricsText writes the families of this package in the Prometheus
// text format. The counter is written from 0, so the first increase pages.
func WriteMetricsText(w io.Writer) {
	_, _ = io.WriteString(w, "# HELP elitea_security_signal_partition_delete_unconfirmed_total Deleted projects' signal partitions removed after the export grace without a final checkpoint at every enabled sink.\n")
	_, _ = io.WriteString(w, "# TYPE elitea_security_signal_partition_delete_unconfirmed_total counter\n")
	_, _ = io.WriteString(w, "elitea_security_signal_partition_delete_unconfirmed_total "+strconv.FormatInt(unconfirmedPartitions.Load(), 10)+"\n")
}
