package securitysignal

// Epoch rotation (issue 2631) and the verifier around a pruned closed epoch,
// against the real ledger. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// appendAt appends one entry of projectID with the epoch clock at now.
func appendAt(t *testing.T, pool *pgxpool.Pool, projectID int64, n int, now time.Time) Row {
	t.Helper()
	ctx := context.Background()
	appender := NewAppenderWithClock(nil, func() time.Time { return now })
	var row Row
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = appender.Append(ctx, tx, testEntry(projectID, n))
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	return row
}

// The platform partition rotates at exactly a week after its epoch's first
// row, a project partition at exactly a calendar month; one second before,
// the write stays in the open epoch. Every epoch verifies on its own and the
// head stays consistent.
func TestAppendRotatesTheEpochAtTheBoundary(t *testing.T) {
	pool := newLedgerPool(t, 4)
	for _, c := range []struct {
		name      string
		projectID int64
		partition string
	}{{"platform, a week", 0, PlatformPartition}, {"project, a month", 21, part("21")}} {
		t.Run(c.name, func(t *testing.T) {
			first := appendAt(t, pool, c.projectID, 0, time.Now())
			if first.Epoch != 1 || first.PartitionSeq != 1 {
				t.Fatalf("first row at %d/%d", first.Epoch, first.PartitionSeq)
			}
			boundary := EpochBoundary(c.partition, first.RecordedAt)
			before := appendAt(t, pool, c.projectID, 1, boundary.Add(-time.Second))
			if before.Epoch != 1 || before.PartitionSeq != 2 {
				t.Fatalf("one second before the boundary: %d/%d, want 1/2", before.Epoch, before.PartitionSeq)
			}
			// The rotation writes the epoch link as partition_seq 1 (E0.7b);
			// the signal is partition_seq 2.
			at := appendAt(t, pool, c.projectID, 2, boundary)
			if at.Epoch != 2 || at.PartitionSeq != 2 {
				t.Fatalf("at the boundary: %d/%d, want 2/2", at.Epoch, at.PartitionSeq)
			}
			// The new epoch's age runs from its own first row (recorded by
			// the database, so in real time here).
			next := appendAt(t, pool, c.projectID, 3, at.RecordedAt.Add(time.Hour))
			if next.Epoch != 2 || next.PartitionSeq != 3 {
				t.Fatalf("after the rotation: %d/%d, want 2/3", next.Epoch, next.PartitionSeq)
			}
			if report := verifyEpoch(t, pool, c.partition, 1); report.Break != nil || report.Checked != 2 || report.Current {
				t.Fatalf("closed epoch: %+v", report)
			}
			if report := verifyEpoch(t, pool, c.partition, 2); report.Break != nil || report.Checked != 3 || !report.Current {
				t.Fatalf("open epoch: %+v", report)
			}
		})
	}
	// A project partition does not rotate after a week.
	first := appendAt(t, pool, 22, 0, time.Now())
	if row := appendAt(t, pool, 22, 1, first.RecordedAt.Add(8*24*time.Hour)); row.Epoch != 1 {
		t.Fatalf("a project partition rotated after eight days: epoch %d", row.Epoch)
	}
}

// Retention deletes a closed epoch from its newest end (the elitea-scheduler
// epoch sweeper). Neither a partly pruned closed epoch nor a fully pruned
// one is reported as broken, and the open epoch still verifies against the
// head. The rows are removed with the triggers off: the delete function
// only admits rows older than the 400-day maximum, which an append cannot
// write.
func TestVerifierAcceptsAClosedEpochPrunedFromItsNewestEnd(t *testing.T) {
	pool := newLedgerPool(t, 4)
	appendMany(t, pool, 31, 10, 10)
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000031")
	appendMany(t, pool, 31, 3, 3)

	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000031' AND epoch = 1 AND partition_seq > 6`)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000031", 1); report.Break != nil || report.Checked != 6 || report.Current {
		t.Fatalf("partly pruned closed epoch: %+v", report)
	}
	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000031' AND epoch = 1`)
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000031", 1); report.Break != nil || report.Checked != 0 {
		t.Fatalf("fully pruned closed epoch: %+v", report)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000031", 2); report.Break != nil || report.Checked != 3 || !report.Current {
		t.Fatalf("open epoch after the prune: %+v", report)
	}
	// The function still refuses the open epoch and an unexpired closed one.
	var deletable bool
	for _, epoch := range []int64{1, 2} {
		if err := pool.QueryRow(context.Background(), `SELECT elitea_runtime.security_signal_row_deletable('31', $1)`, epoch).Scan(&deletable); err != nil || deletable {
			t.Fatalf("epoch %d: deletable %v (%v)", epoch, deletable, err)
		}
	}
}

// Without a test clock the rule uses the database clock, the same clock
// that stamps recorded_at, so a replica's own clock plays no part: an epoch
// whose first row the database recorded eight days ago rotates on the next
// append, and a fresh epoch does not.
func TestRotationUsesTheDatabaseClock(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	// A first platform row recorded eight days ago (an INSERT may set
	// recorded_at; the head advances by one row, as the guard admits).
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ('00000000-0000-0000-0000-000000000000') ON CONFLICT (partition) DO NOTHING;
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_guid, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash, recorded_at)
VALUES ('00000000-0000-0000-0000-000000000000', 1, 1, gen_random_uuid(), '00000000-0000-0000-0000-000000000000', 'platform.sink_changed', 'platform', 'low',
        clock_timestamp() - interval '8 days', '{}', decode(repeat('00', 32), 'hex'),
        decode(repeat('ab', 32), 'hex'), clock_timestamp() - interval '8 days');
UPDATE elitea_runtime.security_signal_heads
   SET last_seq = 1, last_hash = decode(repeat('ab', 32), 'hex') WHERE partition = '00000000-0000-0000-0000-000000000000'`); err != nil {
		t.Fatal(err)
	}
	appender := NewAppender(nil)
	appendOne := func(projectID int64, n int) Row {
		var row Row
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			row, err = appender.Append(ctx, tx, testEntry(projectID, n))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	if row := appendOne(0, 1); row.Epoch != 2 || row.PartitionSeq != 2 {
		t.Fatalf("after an eight-day-old first row: %d/%d, want 2/2 (after the link)", row.Epoch, row.PartitionSeq)
	}
	if row := appendOne(0, 2); row.Epoch != 2 || row.PartitionSeq != 3 {
		t.Fatalf("in the fresh epoch: %d/%d, want 2/3", row.Epoch, row.PartitionSeq)
	}
}
