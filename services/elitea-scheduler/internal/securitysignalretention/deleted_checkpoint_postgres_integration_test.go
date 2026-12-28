package securitysignalretention

// The wait for the final checkpoint of a deleted project's partition
// (ADR-0058 decision 7, story E0.16b, issue 2642), against a real
// PostgreSQL: an enabled sink that received signals of the partition and has
// no "deleted" checkpoint of it holds the whole partition; once the
// checkpoint is recorded, or the sink is deleted, it goes; past the grace it
// goes anyway and is counted as unconfirmed.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

func withCheckpointTable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	withExportTables(t, pool)
	applyFile(t, pool, "0337_audit_export_checkpoints.sql")
	if err := testpg.RetypeIDColumns(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

// delivered marks the sink's position in partition as having delivered
// something (delivery_seq > 0).
func delivered(t *testing.T, pool *pgxpool.Pool, sink, partition string, seq int64) {
	t.Helper()
	exec(t, pool, `
UPDATE elitea_runtime.audit_export_cursors c SET delivery_seq = $3
  FROM elitea_runtime.audit_export_sinks k
 WHERE k.id = c.sink_id AND k.name = $1 AND c.stream = 'security_signal' AND c.partition_key = $2`, sink, partition, seq)
}

func recordFinalCheckpoint(t *testing.T, pool *pgxpool.Pool, sink, partition string) {
	t.Helper()
	exec(t, pool, `
INSERT INTO elitea_runtime.audit_export_checkpoints (stream, sink_id, partition_key, delivery_seq_high, chain_status, delivery_seq)
SELECT 'security_signal', id, $2, 4, 'deleted', 5 FROM elitea_runtime.audit_export_sinks WHERE name = $1`, sink, partition)
}

func TestADeletedPartitionWaitsForTheFinalCheckpointOfEverySink(t *testing.T) {
	pool := newProjectDB(t)
	withCheckpointTable(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(11))
	insertEpoch(t, pool, gp(11), 1, 4, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(11), 1, 4, nil)
	// Both sinks received every signal; neither has the final checkpoint.
	signalSink(t, pool, "one", true, gp(11), 1, 4)
	signalSink(t, pool, "two", true, gp(11), 1, 4)
	delivered(t, pool, "one", gp(11), 4)
	delivered(t, pool, "two", gp(11), 4)
	recordDeletion(t, pool, gp(11))
	var deletedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM centry.project_deletions WHERE project_id = $1`, gp(11)).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	within := deletedAt.Add(time.Hour)

	stats, err := sweeperAt(t, pool, within).SweepProjects(ctx)
	if err != nil || stats.Rows != 0 || stats.CheckpointHeld != 1 || stats.Partitions != 0 {
		t.Fatalf("no final checkpoint: %+v %v", stats, err)
	}
	// One sink confirmed: still held for the other.
	recordFinalCheckpoint(t, pool, "one", gp(11))
	if stats, err = sweeperAt(t, pool, within).SweepProjects(ctx); err != nil || stats.Rows != 0 || stats.CheckpointHeld != 1 {
		t.Fatalf("one sink confirmed: %+v %v", stats, err)
	}
	// The other sink is deleted (its position goes with it): the partition goes.
	exec(t, pool, `DELETE FROM elitea_runtime.audit_export_sinks WHERE name = 'two'`)
	before := unconfirmedPartitions.Load()
	if stats, err = sweeperAt(t, pool, within).SweepProjects(ctx); err != nil || stats.Rows != 4 || stats.Partitions != 1 {
		t.Fatalf("every remaining sink confirmed: %+v %v", stats, err)
	}
	if unconfirmedPartitions.Load() != before {
		t.Fatal("a confirmed deletion was counted as unconfirmed")
	}
}

// A sink that stays down past the grace does not hold the partition for
// ever; the deletion is counted as unconfirmed, once.
func TestADownSinkDoesNotHoldTheDeletionPastTheGrace(t *testing.T) {
	pool := newProjectDB(t)
	withCheckpointTable(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(12))
	insertEpoch(t, pool, gp(12), 1, 3, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(12), 1, 3, nil)
	signalSink(t, pool, "down", true, gp(12), 1, 3)
	delivered(t, pool, "down", gp(12), 3)
	recordDeletion(t, pool, gp(12))
	var deletedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM centry.project_deletions WHERE project_id = $1`, gp(12)).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}
	before := unconfirmedPartitions.Load()
	stats, err := sweeperAt(t, pool, deletedAt.Add(73*time.Hour)).SweepProjects(ctx)
	if err != nil || stats.Rows != 3 || stats.Partitions != 1 || stats.CheckpointHeld != 0 {
		t.Fatalf("past the grace: %+v %v", stats, err)
	}
	if got := unconfirmedPartitions.Load() - before; got != 1 {
		t.Fatalf("the unconfirmed counter moved by %d, want 1", got)
	}
	// Another pass finds nothing of the partition and counts nothing more.
	if _, err := sweeperAt(t, pool, deletedAt.Add(74*time.Hour)).SweepProjects(ctx); err != nil {
		t.Fatal(err)
	}
	if got := unconfirmedPartitions.Load() - before; got != 1 {
		t.Fatalf("after another pass the counter moved by %d, want 1", got)
	}
}

// An administrator sink (not an operator sink) never gets a final checkpoint from
// elitea-main, so it does not hold the partition and is not counted.
func TestANonOperatorSinkDoesNotHold(t *testing.T) {
	pool := newProjectDB(t)
	withCheckpointTable(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(14))
	insertEpoch(t, pool, gp(14), 1, 2, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(14), 1, 2, nil)
	signalSink(t, pool, "admin_sink", true, gp(14), 1, 2)
	delivered(t, pool, "admin_sink", gp(14), 2)
	exec(t, pool, `UPDATE elitea_runtime.audit_export_sinks SET origin = 'administrator' WHERE name = 'admin_sink'`)
	recordDeletion(t, pool, gp(14))
	before := unconfirmedPartitions.Load()
	stats, err := sweeperAt(t, pool, time.Now().Add(time.Hour)).SweepProjects(ctx)
	if err != nil || stats.CheckpointHeld != 0 || stats.Partitions != 1 {
		t.Fatalf("stats %+v %v", stats, err)
	}
	if unconfirmedPartitions.Load() != before {
		t.Fatal("a non-operator sink was counted as unconfirmed")
	}
}

// A sink that never delivered anything of the partition does not hold it.
func TestASinkThatDeliveredNothingDoesNotHold(t *testing.T) {
	pool := newProjectDB(t)
	withCheckpointTable(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(13))
	insertEpoch(t, pool, gp(13), 1, 2, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(13), 1, 2, nil)
	signalSink(t, pool, "late", true, gp(13), 1, 2) // delivery_seq 0
	recordDeletion(t, pool, gp(13))
	stats, err := sweeperAt(t, pool, time.Now().Add(time.Hour)).SweepProjects(ctx)
	if err != nil || stats.CheckpointHeld != 0 || stats.Partitions != 1 {
		t.Fatalf("stats %+v %v", stats, err)
	}
}

// A deleted project's own project sink (E4.13a, issue 2400) receives the
// final checkpoint like an operator sink, so it holds the partition until
// that checkpoint is recorded.
func TestAProjectSinkHoldsForItsFinalCheckpoint(t *testing.T) {
	pool := newProjectDB(t)
	withCheckpointTable(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(15))
	insertEpoch(t, pool, gp(15), 1, 2, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(15), 1, 2, nil)
	signalSink(t, pool, "p15_siem", true, gp(15), 1, 2)
	delivered(t, pool, "p15_siem", gp(15), 2)
	exec(t, pool, `UPDATE elitea_runtime.audit_export_sinks SET origin = 'project', project_id = $1 WHERE name = 'p15_siem'`, gp(15))
	recordDeletion(t, pool, gp(15))
	stats, err := sweeperAt(t, pool, time.Now().Add(time.Hour)).SweepProjects(ctx)
	if err != nil || stats.CheckpointHeld != 1 {
		t.Fatalf("without its final checkpoint the project sink did not hold: %+v %v", stats, err)
	}
	recordFinalCheckpoint(t, pool, "p15_siem", gp(15))
	stats, err = sweeperAt(t, pool, time.Now().Add(time.Hour)).SweepProjects(ctx)
	if err != nil || stats.CheckpointHeld != 0 || stats.Partitions != 1 {
		t.Fatalf("with its final checkpoint: %+v %v", stats, err)
	}
}
