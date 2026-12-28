package auditexport

// The final checkpoint of a deleted project's signal partition (ADR-0058
// decision 7, story E0.16b, issue 2642), against a real PostgreSQL: once a
// project is deleted, each enabled sink that received its signals gets one
// signed chain.checkpoint with chain_status "deleted", recorded in
// audit_export_checkpoints, before the partition's rows go; the receiver
// holds it while every row of the partition still exists, and the hourly
// pass never sends another checkpoint of that partition.

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func TestADeletedProjectsPartitionGetsAFinalCheckpointBeforeItsRowsGo(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	signer := testCheckpointSigner()
	one, two := &keepingSink{name: "one"}, &keepingSink{name: "two"}
	on := true
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{one, two}, FromBeginning: true, BatchSize: 50, SignalsVariable: &on,
		Chain: ChainCheck{Signer: signer}, CheckpointInterval: -1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	appendSignals(t, pool, 9011, 3)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// While the project exists nothing final is sent.
	if n, err := relay.DeletedCheckpoints(ctx); err != nil || n != 0 {
		t.Fatalf("before the deletion: %d %v", n, err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, testProject(9011)); err != nil {
		t.Fatal(err)
	}
	rowsAt := func() int {
		return countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = `+"'"+testPartition(9011)+"'")
	}
	stored := rowsAt()
	n, err := relay.DeletedCheckpoints(ctx)
	if err != nil || n != 2 {
		t.Fatalf("final checkpoints sent: %d %v, want one per sink", n, err)
	}
	public, _ := signer.PublicKeys()
	for _, sink := range []*keepingSink{one, two} {
		var final []Event
		for _, e := range sink.checkpoints() {
			if d := e.Details.(CheckpointDetails); d.ChainStatus == ChainStatusDeleted {
				final = append(final, e)
			}
		}
		if len(final) != 1 {
			t.Fatalf("sink %s received %d final checkpoints", sink.name, len(final))
		}
		d := final[0].Details.(CheckpointDetails)
		if d.Partition != testPartition(9011) || d.DeliverySeqHigh == nil || d.Length == nil || *d.Length != 3 || d.Epoch == nil {
			t.Fatalf("sink %s: final checkpoint %+v", sink.name, d)
		}
		if err := VerifyCheckpoint(public, final[0], d); err != nil {
			t.Fatalf("sink %s: the final checkpoint does not verify: %v", sink.name, err)
		}
	}
	// Received while every row of the partition still existed.
	if got := rowsAt(); got != stored || stored != 3 {
		t.Fatalf("rows when the checkpoint arrived: %d of %d", got, stored)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.audit_export_checkpoints
	 WHERE stream = 'security_signal' AND partition_key = '`+testPartition(9011)+`' AND chain_status = 'deleted'`); n != 2 {
		t.Fatalf("%d recorded final checkpoints, want 2", n)
	}
	// Sent once; the hourly pass sends no other checkpoint of the partition.
	if n, err := relay.DeletedCheckpoints(ctx); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	if _, err := relay.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sink := range []*keepingSink{one, two} {
		for _, e := range sink.checkpoints() {
			if d := e.Details.(CheckpointDetails); d.Partition == testPartition(9011) && d.ChainStatus != ChainStatusDeleted {
				t.Fatalf("sink %s received a checkpoint of the ended chain after its final one", sink.name)
			}
		}
	}

	// The project comes back with the same id before the partition goes
	// (its deletion record is gone): the chain continues, so the hourly
	// pass checkpoints it again and that checkpoint replaces the final one.
	if _, err := pool.Exec(ctx, `DELETE FROM centry.project_deletions WHERE project_id = $1`, testProject(9011)); err != nil {
		t.Fatal(err)
	}
	appendSignals(t, pool, 9011, 1)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sink := range []*keepingSink{one, two} {
		cps := sink.checkpoints()
		last := cps[len(cps)-1].Details.(CheckpointDetails)
		if last.Partition != testPartition(9011) || last.ChainStatus == ChainStatusDeleted || last.Length == nil || *last.Length != 4 {
			t.Fatalf("sink %s: the continued chain's checkpoint %+v", sink.name, last)
		}
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.audit_export_checkpoints
	 WHERE stream = 'security_signal' AND partition_key = '`+testPartition(9011)+`' AND chain_status = 'deleted'`); n != 0 {
		t.Fatalf("%d final checkpoints still recorded for the continued chain", n)
	}
}

// A sink whose position has not reached the partition's last signal gets no
// final checkpoint yet.
func TestNoFinalCheckpointBeforeTheSinkHasEverySignal(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	sink := &keepingSink{name: "one"}
	on := true
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{sink}, FromBeginning: true, BatchSize: 2, SignalsVariable: &on,
		Chain: ChainCheck{Signer: testCheckpointSigner()}, CheckpointInterval: -1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	appendSignals(t, pool, 9012, 2)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	appendSignals(t, pool, 9012, 1) // not yet delivered
	if _, err := pool.Exec(ctx, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, testProject(9012)); err != nil {
		t.Fatal(err)
	}
	if n, err := relay.DeletedCheckpoints(ctx); err != nil || n != 0 {
		t.Fatalf("a sink behind the head got a final checkpoint: %d %v", n, err)
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := relay.DeletedCheckpoints(ctx); err != nil || n != 1 {
		t.Fatalf("after the drain: %d %v", n, err)
	}
}
