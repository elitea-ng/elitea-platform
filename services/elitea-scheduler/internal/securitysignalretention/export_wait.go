package securitysignalretention

// Expiry before export (ADR-0058 "Expiry before export", story E4.9, issue
// 2396). Elitea-main's export relay keeps, per enabled sink and chain
// partition, the position of the last signal it delivered (stream
// security_signal in elitea_runtime.audit_export_cursors, last_txid = epoch,
// last_id = partition_seq). An epoch that may go is held while an ENABLED
// sink record's position in its partition is behind one of its signals,
// but only until the epoch has been expired for the export grace: after
// that it is deleted, and the batch that deletes it records, per sink
// behind a deleted signal, the exact number of signals that sink never
// received (elitea_runtime.audit_export_expiry_losses, shared 0311), in
// the same statement. Main raises platform.export_degraded and counts the
// loss from that row; the scheduler never calls Main.
//
// An epoch expires when its newest row is older than the retention maximum
// (the retention pass), or when its project was deleted (the
// project-deletion pass: the journal row's time). A disabled sink record
// never holds, and a deleted one took its positions with it. The chain's
// epoch links are never exported, so they never hold and are never
// counted. A database without the export tables or the loss table (a
// scheduler that runs ahead of Main's migration) keeps the old behaviour:
// no wait.

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// The export grace: 72 hours by default (a weekend outage), bounded as
// Main's auditexport.MinExpiryGrace and MaxExpiryGrace. The chart renders
// one value (main.auditExport.expiryGrace) to both processes.
const (
	DefaultExportGrace = 72 * time.Hour
	MinExportGrace     = time.Hour
	MaxExportGrace     = 90 * 24 * time.Hour
)

// exportWaitPresentSQL tells a database with the export positions, the sink
// records (0305) and the loss table (0311) from one without.
const exportWaitPresentSQL = `SELECT to_regclass('elitea_runtime.audit_export_cursors') IS NOT NULL
	AND to_regclass('elitea_runtime.audit_export_sinks') IS NOT NULL
	AND to_regclass('elitea_runtime.audit_export_expiry_losses') IS NOT NULL`

// exportBehindSQL is true when an enabled sink's position in partition $1
// is behind a signal (not an epoch link) of epoch $2.
const exportBehindSQL = `
SELECT EXISTS (
    SELECT 1
      FROM elitea_runtime.audit_export_cursors AS c
      JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
     WHERE c.stream = 'security_signal' AND c.partition_key = $1
       AND (c.last_txid, c.last_id) < ($2::bigint, (
            SELECT max(s.partition_seq) FROM elitea_runtime.security_signals AS s
             WHERE s.partition = $1 AND s.epoch = $2 AND s.signal_type <> 'chain.epoch_link')))`

// projectDeletedAtSQL is when the project of partition $1 was deleted (the
// journal row, Main shared 0161).
const projectDeletedAtSQL = `SELECT created_at FROM centry.project_deletions WHERE project_id = $1::bigint`

// signalBatchTail is how both batch statements end, whatever their
// indentation.
var signalBatchTail = regexp.MustCompile(`\s*DELETE FROM elitea_runtime\.security_signals AS victim\s+USING doomed\s+WHERE victim\.id = doomed\.id\s*$`)

// countingSignalLosses turns a batch statement over partition $1 and epoch
// $2 into one that deletes the same rows, records the loss of every enabled
// sink whose position is behind a deleted signal, and returns how many rows
// it deleted.
func countingSignalLosses(statement string) string {
	loc := signalBatchTail.FindStringIndex(statement)
	if loc == nil {
		panic("securitysignalretention: a batch statement does not end in its DELETE")
	}
	return statement[:loc[0]] + `, gone AS (
DELETE FROM elitea_runtime.security_signals AS victim
 USING doomed
 WHERE victim.id = doomed.id
RETURNING victim.partition_seq, victim.signal_type, victim.recorded_at
), lost AS (
INSERT INTO elitea_runtime.audit_export_expiry_losses (stream, sink_id, sink_name, rows, oldest_at, newest_at)
SELECT 'security_signal', k.id, k.name, count(*), min(g.recorded_at), max(g.recorded_at)
  FROM gone AS g
  JOIN elitea_runtime.audit_export_cursors AS c ON c.stream = 'security_signal' AND c.partition_key = $1
  JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
 WHERE g.signal_type <> 'chain.epoch_link'
   AND ($2::bigint, g.partition_seq) > (c.last_txid, c.last_id)
 GROUP BY k.id, k.name
RETURNING rows
)
SELECT (SELECT count(*) FROM gone), (SELECT coalesce(sum(rows), 0) FROM lost)::bigint`
}

// exportWaitPresent reports whether the export wait applies on this
// database.
func (s *Sweeper) exportWaitPresent(ctx context.Context) (bool, error) {
	var present bool
	if err := s.store.QueryRow(ctx, exportWaitPresentSQL).Scan(&present); err != nil {
		return false, fmt.Errorf("check the export tables: %w", err)
	}
	return present, nil
}

// exportHeld reports whether an enabled sink still waits for the epoch,
// which expired at expiredAt: true while a sink is behind and the grace
// has not ended.
func (s *Sweeper) exportHeld(ctx context.Context, epoch Epoch, expiredAt time.Time) (bool, error) {
	if !s.now().UTC().Before(expiredAt.Add(s.cfg.ExportGrace)) {
		return false, nil
	}
	var behind bool
	if err := s.store.QueryRow(ctx, exportBehindSQL, epoch.Partition, epoch.Epoch).Scan(&behind); err != nil {
		return false, fmt.Errorf("read the export positions of partition %s: %w", epoch.Partition, err)
	}
	return behind, nil
}
