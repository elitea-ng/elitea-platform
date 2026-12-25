package securitysignalretention

// Deletion of a deleted project's signal partition (ADR-0058 decision 7
// "Project deletion", story E0.16a, issue 2562).
//
// # Which partitions
//
// A partition is a deleted project's when centry.project_deletions (Main
// shared 0161) has a row for the project AND no centry.project row exists
// for the id (elitea_runtime.security_signal_project_deleted, shared 0309).
// The journal row is written by the transaction that deletes the project
// row, so the partition goes as soon as the project is gone, not after the
// cleanup steps (completed_at is not read). An id can come back: while a
// centry.project row exists for it the partition is not touched, and every
// statement below re-checks that in its own transaction. The scheduler reads
// the journal directly (a restated database contract): Main does not call
// the scheduler, nor the reverse.
//
// # What goes, in which order
//
//  1. Ledger rows, epoch by epoch from the oldest, each epoch in batches of
//     its newest rows first, of ANY epoch (open or closed, expired or not).
//     An epoch an active legal hold pins (a project hold on the project, an
//     agent hold in it, a user hold whose person has a row in it) is
//     skipped and counted, and goes on a later pass after the release; the
//     next epoch's signed link stays while the pinned epoch is stored, as
//     in the retention pass. The reviews of the deleted rows go in the same
//     statement (when the reviews table exists); notice references cascade.
//  2. Once no ledger row of the partition is left: its coalescing windows
//     (their references cascade) and its rule counters, in batches. A
//     partition a hold keeps, whole or in part, keeps them.
//  3. Then its head row, through the head guard's own function
//     (security_signal_head_deletable): a later signal of the id starts a
//     new chain.
//
// The ledger's DELETE trigger and the head guard ask the functions of shared
// 0309 for every row; the statements repeat them as filters. A DELETE of
// the same rows without the journal row, or while the project row exists,
// is refused by the trigger. The pass does not depend on the retention
// policy (keep forever does not stop it) and runs under the maintenance
// gate. Config.Hold and the export wait of E4.9 (export_wait.go) hold a
// deleted project's epochs as they hold expired ones; for the export wait
// a deleted project's epoch expired when the project was deleted (the
// journal row), so an enabled sink behind it holds it for the grace after
// the deletion, and the loss is recorded when it goes. Before anything goes,
// the partition waits for the final "deleted" checkpoint of every enabled
// sink that received it (E0.16b, deleted_checkpoint.go). One partition whose
// deletion fails never holds back the others. Each batch is its own transaction under the partition's advisory
// lock, shared with the retention pass, so two sweepers never work one
// partition at once.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// Restated table names: the reviews table (E5.5a, issue 2407; contract: a
// signal_id column naming the ledger row id) and the counters of shared
// 0298. Each may be absent; the pass skips it.
const (
	reviewsTable  = "elitea_runtime.security_signal_reviews"
	countersTable = "elitea_runtime.security_signal_counters"
	windowsTable  = "elitea_runtime.security_signal_windows"
)

// projectPassPresentSQL tells a database with the ledger and shared 0309
// from one without. Without the project test no project partition is
// deleted, so a scheduler that runs ahead of the migration deletes nothing.
const projectPassPresentSQL = `SELECT to_regclass('elitea_runtime.security_signals') IS NOT NULL
	AND to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL
	AND to_regclass('centry.project_deletions') IS NOT NULL
	AND to_regclass('centry.project') IS NOT NULL
	AND to_regprocedure('elitea_runtime.security_signal_project_deleted(text)') IS NOT NULL
	AND to_regprocedure('elitea_runtime.security_signal_head_deletable(text)') IS NOT NULL`

const sideTablesSQL = `SELECT to_regclass('` + windowsTable + `') IS NOT NULL,
	to_regclass('` + countersTable + `') IS NOT NULL,
	to_regclass('` + reviewsTable + `') IS NOT NULL`

// deletedPartitionsSQL lists deleted projects that still have a head, a
// ledger row, a window or a counter, above the project GUID $1 (a keyset
// page, NULL for the first, so partitions a hold keeps never crowd the others out); the windows
// and counters probes are left out when their table does not exist.
func deletedPartitionsSQL(windows, counters bool) string {
	// The partitions closed to the project's GUID are the project's old chains
	// (shared 0433): their rows go with the project too.
	probes := `EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads AS h WHERE h.partition = d.project_id::text OR h.closed_to = d.project_id::text)
        OR EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s WHERE s.partition = d.project_id::text)`
	if windows {
		probes += `
        OR EXISTS (SELECT 1 FROM ` + windowsTable + ` AS w WHERE w.partition = d.project_id::text)`
	}
	if counters {
		probes += `
        OR EXISTS (SELECT 1 FROM ` + countersTable + ` AS c WHERE c.project_id = d.project_id)`
	}
	return `
SELECT d.project_id::text
  FROM centry.project_deletions AS d
 WHERE ($1::uuid IS NULL OR d.project_id > $1::uuid)
   AND NOT EXISTS (SELECT 1 FROM centry.project AS p WHERE p.id = d.project_id)
   AND (` + probes + `)
 ORDER BY d.project_id
 LIMIT $2`
}

// closedPartitionsSQL lists the old partitions (of the numbers of before the
// switch) that were closed to the project with GUID $1, whose rows are still
// stored.
const closedPartitionsSQL = `
SELECT h.partition FROM elitea_runtime.security_signal_heads AS h
 WHERE h.closed_to = $1::text AND h.partition ~ '^(0|[1-9][0-9]{0,18})$'
 ORDER BY h.partition`

// nextEpochSQL is the partition's lowest stored epoch above $2 (one probe
// of the chain key).
const nextEpochSQL = `
SELECT s.epoch FROM elitea_runtime.security_signals AS s
 WHERE s.partition = $1 AND s.epoch > $2
 ORDER BY s.epoch, s.partition_seq
 LIMIT 1`

// projectEpochSQL answers, in the batch's transaction: the project is still
// deleted, the epoch still holds a row that is not a kept link, and a hold
// pins it.
const projectEpochSQL = `
SELECT elitea_runtime.security_signal_project_deleted($1),
       EXISTS (SELECT 1 FROM elitea_runtime.security_signals
                WHERE partition = $1 AND epoch = $2 AND ` + notKeptLinkSQL + `),
       coalesce(elitea_runtime.security_signal_epoch_pinned($1, $2), false)`

// projectBatchSQL deletes at most $3 of the newest rows of one epoch of a
// deleted project's partition, never a kept link, with the reviews of those
// rows when withReviews. The gate asks the trigger's function once.
func projectBatchSQL(withReviews bool) string {
	reviews := ""
	if withReviews {
		reviews = `, reviews AS (
    DELETE FROM ` + reviewsTable + ` AS r USING doomed WHERE r.signal_id = doomed.id
)`
	}
	return `
WITH gate AS MATERIALIZED (
    SELECT coalesce(elitea_runtime.security_signal_row_deletable($1, $2), false)
           AND elitea_runtime.security_signal_project_deleted($1) AS ok
), doomed AS (
    SELECT id
      FROM elitea_runtime.security_signals, gate
     WHERE gate.ok
       AND partition = $1 AND epoch = $2
       AND ` + notKeptLinkSQL + `
     ORDER BY partition_seq DESC
     LIMIT $3
)` + reviews + `
DELETE FROM elitea_runtime.security_signals AS victim
 USING doomed
 WHERE victim.id = doomed.id`
}

// partitionEmptySQL: the project is still deleted and no ledger row of the
// partition is left (the windows, counters and head may go).
const partitionEmptySQL = `
SELECT elitea_runtime.security_signal_project_deleted($1)
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals WHERE partition = $1)`

const deleteWindowsSQL = `
DELETE FROM ` + windowsTable + `
 WHERE id IN (SELECT id FROM ` + windowsTable + ` WHERE partition = $1 LIMIT $2)`

const deleteCountersSQL = `
DELETE FROM ` + countersTable + `
 WHERE (rule_id, group_key, member_id) IN (
       SELECT rule_id, group_key, member_id FROM ` + countersTable + ` WHERE project_id = $1::uuid LIMIT $2)`

// lockHeadSQL waits for an append in flight on the partition (Main locks
// the head row first); the delete that follows is a new statement, so it
// sees that append's row and the head guard refuses.
const lockHeadForDeleteSQL = `SELECT 1 FROM elitea_runtime.security_signal_heads WHERE partition = $1 FOR UPDATE`

const deleteHeadSQL = `
DELETE FROM elitea_runtime.security_signal_heads
 WHERE partition = $1 AND elitea_runtime.security_signal_head_deletable($1)`

// ProjectStats is what one project-deletion pass did.
type ProjectStats struct {
	Suppressed bool
	// Absent: the database has no ledger or no shared 0309 yet.
	Absent bool
	// Partitions counts deleted projects' partitions the pass removed to the
	// end (head included).
	Partitions int
	// Rows, Windows and Counters count deleted rows; Heads deleted heads.
	Rows, Windows, Counters int64
	Heads                   int
	Batches                 int
	// Pinned counts epochs a legal hold kept; Held epochs Config.Hold kept
	// (the export wait of E4.9); Busy partitions another sweeper held;
	// Failed partitions whose deletion failed this pass (the others still
	// went; the errors are returned at the end).
	Pinned, Held, Busy, Failed int
	// ExportHeld counts epochs an enabled export sink still waits for
	// inside the grace (counted in Held too); Lost the signals deleted past
	// an enabled sink's position, summed over the sinks.
	ExportHeld int
	Lost       int64
	// CheckpointHeld counts partitions held whole for a sink's final
	// "deleted" checkpoint inside the grace (E0.16b; counted in Held too).
	CheckpointHeld int
}

// SweepProjects runs one project-deletion pass.
func (s *Sweeper) SweepProjects(ctx context.Context) (ProjectStats, error) {
	var stats ProjectStats
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	var present bool
	if err := s.store.QueryRow(ctx, projectPassPresentSQL).Scan(&present); err != nil {
		return stats, fmt.Errorf("check the project deletion functions: %w", err)
	}
	if !present {
		stats.Absent = true
		return stats, nil
	}
	var windows, counters, reviews bool
	if err := s.store.QueryRow(ctx, sideTablesSQL).Scan(&windows, &counters, &reviews); err != nil {
		return stats, fmt.Errorf("check the signal side tables: %w", err)
	}
	wait, err := s.exportWaitPresent(ctx)
	if err != nil {
		return stats, err
	}
	// One partition whose deletion fails never holds back the others: the
	// error is kept and the pass goes on.
	var failures []error
	// after is the keyset position: empty for the first page, then the project
	// GUID of the last partition listed.
	after := ""
	for stats.Batches < s.cfg.MaxBatchesPerPass {
		partitions, err := s.deletedPartitions(ctx, windows, counters, after)
		if err != nil {
			return stats, errors.Join(append(failures, err)...)
		}
		for _, partition := range partitions {
			after = partition
			if stats.Batches >= s.cfg.MaxBatchesPerPass {
				break
			}
			if err := ctx.Err(); err != nil {
				return stats, errors.Join(append(failures, err)...)
			}
			if err := s.deletePartition(ctx, partition, partition, false, windows, counters, reviews, wait, &stats); err != nil {
				stats.Failed++
				failures = append(failures, err)
			}
			// The old partitions closed to the project (shared 0433) go with it.
			for _, old := range s.closedPartitions(ctx, partition, &failures) {
				if stats.Batches >= s.cfg.MaxBatchesPerPass {
					break
				}
				if err := s.deletePartition(ctx, old, partition, true, windows, counters, reviews, wait, &stats); err != nil {
					stats.Failed++
					failures = append(failures, err)
				}
			}
		}
		if len(partitions) < candidatesPerScan {
			break
		}
	}
	return stats, errors.Join(failures...)
}

// closedPartitions answers the old partitions closed to a deleted project. A
// failed read is kept in failures and answers none: the next pass reads again.
func (s *Sweeper) closedPartitions(ctx context.Context, project string, failures *[]error) []string {
	rows, err := s.store.Query(ctx, closedPartitionsSQL, project)
	if err != nil {
		*failures = append(*failures, fmt.Errorf("list the old partitions closed to project %s: %w", project, err))
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			*failures = append(*failures, fmt.Errorf("list the old partitions closed to project %s: %w", project, err))
			return nil
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		*failures = append(*failures, fmt.Errorf("list the old partitions closed to project %s: %w", project, err))
		return nil
	}
	return out
}

func (s *Sweeper) deletedPartitions(ctx context.Context, windows, counters bool, after string) ([]string, error) {
	var position any // NULL for the first page
	if after != "" {
		position = after
	}
	rows, err := s.store.Query(ctx, deletedPartitionsSQL(windows, counters), position, candidatesPerScan)
	if err != nil {
		return nil, fmt.Errorf("list deleted projects' signal partitions: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("list deleted projects' signal partitions: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list deleted projects' signal partitions: %w", err)
	}
	return out, nil
}

// deletePartition walks the partition's epochs from the oldest and then
// removes what hangs on the partition. project is the GUID of the deleted
// project (the partition itself for a partition of a GUID); old is true for an
// old partition closed to it, whose counters (keyed by the GUID) are removed with
// the partition of the GUID.
func (s *Sweeper) deletePartition(ctx context.Context, partition, project string, old bool, windows, counters, reviews, wait bool, stats *ProjectStats) error {
	var (
		deletedAt   time.Time
		unconfirmed bool
	)
	if wait {
		if err := s.store.QueryRow(ctx, projectDeletedAtSQL, project).Scan(&deletedAt); err != nil {
			return fmt.Errorf("read when the project of partition %s was deleted: %w", partition, err)
		}
		// E0.16b: the partition waits, whole, for the final "deleted"
		// checkpoint of every enabled sink that received it, within the
		// grace (deleted_checkpoint.go).
		held, goesUnconfirmed, err := s.deletedCheckpointWait(ctx, partition, deletedAt)
		if err != nil {
			return err
		}
		unconfirmed = goesUnconfirmed
		if held {
			stats.Held++
			stats.CheckpointHeld++
			return nil
		}
	}
	var after int64
	for {
		var epoch int64
		err := s.store.QueryRow(ctx, nextEpochSQL, partition, after).Scan(&epoch)
		if isNoRows(err) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the epochs of partition %s: %w", partition, err)
		}
		after = epoch
		if s.cfg.Hold != nil {
			// The export wait (E4.9) holds a deleted project's epochs as it
			// holds expired ones; the partition's rest then stays too.
			held, err := s.cfg.Hold(ctx, Epoch{Partition: partition, Epoch: epoch})
			if err != nil {
				return fmt.Errorf("read the hold of partition %s epoch %d: %w", partition, epoch, err)
			}
			if held {
				stats.Held++
				continue
			}
		}
		if wait {
			held, err := s.exportHeld(ctx, Epoch{Partition: partition, Epoch: epoch}, deletedAt)
			if err != nil {
				return err
			}
			if held {
				stats.Held++
				stats.ExportHeld++
				continue
			}
		}
		outcome, err := s.deleteProjectEpoch(ctx, partition, epoch, reviews, wait, stats)
		if err != nil {
			return err
		}
		switch outcome {
		case epochBusy:
			stats.Busy++
			return nil
		case epochRefused:
			// The project came back (or the function refused): touch
			// nothing more of the partition.
			return nil
		case epochPinned:
			stats.Pinned++
		case epochBudget:
			return nil
		}
	}
	done, err := s.deletePartitionRest(ctx, partition, windows, counters && !old, stats)
	if err != nil {
		return err
	}
	if done {
		stats.Partitions++
		if unconfirmed {
			// Counted when the deletion completes: once per partition.
			unconfirmedPartitions.Add(1)
		}
	}
	return nil
}

func (s *Sweeper) deleteProjectEpoch(ctx context.Context, partition string, epoch int64, reviews, counting bool, stats *ProjectStats) (epochOutcome, error) {
	for {
		if stats.Batches >= s.cfg.MaxBatchesPerPass {
			return epochBudget, nil
		}
		if err := ctx.Err(); err != nil {
			return epochBudget, err
		}
		removed, lost, outcome, err := s.projectBatch(ctx, partition, epoch, reviews, counting)
		if err != nil {
			return epochBudget, err
		}
		if outcome != epochGone {
			return outcome, nil
		}
		stats.Batches++
		stats.Rows += removed
		stats.Lost += lost
		if removed < int64(s.cfg.BatchSize) {
			return epochGone, nil
		}
	}
}

func (s *Sweeper) projectBatch(ctx context.Context, partition string, epoch int64, reviews, counting bool) (removed, lost int64, outcome epochOutcome, err error) {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return 0, 0, epochBudget, fmt.Errorf("begin a project signal deletion batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, partitionLockSQL, partition).Scan(&locked); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("lock security signal partition %s: %w", partition, err)
	}
	if !locked {
		return 0, 0, epochBusy, nil
	}
	var deleted, stored, pinned bool
	if err := tx.QueryRow(ctx, projectEpochSQL, partition, epoch).Scan(&deleted, &stored, &pinned); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("ask whether partition %s epoch %d may go: %w", partition, epoch, err)
	}
	switch {
	case !deleted:
		return 0, 0, epochRefused, nil
	case !stored:
		return 0, 0, epochEmpty, nil
	case pinned:
		return 0, 0, epochPinned, nil
	}
	if counting {
		err = tx.QueryRow(ctx, countingSignalLosses(projectBatchSQL(reviews)), partition, epoch, s.cfg.BatchSize).Scan(&removed, &lost)
	} else {
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, projectBatchSQL(reviews), partition, epoch, s.cfg.BatchSize)
		removed = tag.RowsAffected()
	}
	if err != nil {
		return 0, 0, epochBudget, fmt.Errorf("delete from partition %s epoch %d: %w", partition, epoch, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, epochBudget, fmt.Errorf("commit partition %s epoch %d: %w", partition, epoch, err)
	}
	return removed, lost, epochGone, nil
}

// deletePartitionRest deletes the windows, the counters and the head of a
// partition with no ledger row left, one batch per transaction. It reports
// whether the partition is gone to the end.
func (s *Sweeper) deletePartitionRest(ctx context.Context, partition string, windows, counters bool, stats *ProjectStats) (bool, error) {
	type step struct {
		on    bool
		sql   string
		count *int64
	}
	for _, st := range []step{{windows, deleteWindowsSQL, &stats.Windows}, {counters, deleteCountersSQL, &stats.Counters}} {
		if !st.on {
			continue
		}
		for {
			if stats.Batches >= s.cfg.MaxBatchesPerPass {
				return false, nil
			}
			removed, ok, err := s.restBatch(ctx, partition, st.sql)
			if err != nil || !ok {
				return false, err
			}
			stats.Batches++
			*st.count += removed
			if removed < int64(s.cfg.BatchSize) {
				break
			}
		}
	}
	removed, ok, err := s.restBatch(ctx, partition, "")
	if err != nil || !ok {
		return false, err
	}
	stats.Heads += int(removed)
	return true, nil
}

// restBatch is one transaction under the partition lock: the partition is
// still a deleted project's with no ledger row, then one bounded delete
// (sql), or with sql empty the head. ok false: busy, or not (any more) to
// be deleted.
func (s *Sweeper) restBatch(ctx context.Context, partition, sql string) (int64, bool, error) {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a project signal deletion batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked bool
	if err := tx.QueryRow(ctx, partitionLockSQL, partition).Scan(&locked); err != nil {
		return 0, false, fmt.Errorf("lock security signal partition %s: %w", partition, err)
	}
	if !locked {
		return 0, false, nil
	}
	if sql == "" {
		// The head: lock it first, so an append in flight commits (and
		// its row is seen) before the guard's function decides.
		if _, err := tx.Exec(ctx, lockHeadForDeleteSQL, partition); err != nil {
			return 0, false, fmt.Errorf("lock the head of partition %s: %w", partition, err)
		}
	}
	var empty bool
	if err := tx.QueryRow(ctx, partitionEmptySQL, partition).Scan(&empty); err != nil {
		return 0, false, fmt.Errorf("ask whether partition %s is empty: %w", partition, err)
	}
	if !empty {
		return 0, false, nil
	}
	var removed int64
	if sql == "" {
		tag, err := tx.Exec(ctx, deleteHeadSQL, partition)
		if err != nil {
			return 0, false, fmt.Errorf("delete the head of partition %s: %w", partition, err)
		}
		removed = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, sql, partition, s.cfg.BatchSize)
		if err != nil {
			return 0, false, fmt.Errorf("delete from partition %s: %w", partition, err)
		}
		removed = tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit partition %s: %w", partition, err)
	}
	return removed, true, nil
}
