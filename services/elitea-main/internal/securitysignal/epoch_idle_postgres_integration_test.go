package securitysignal

// Idle epoch rotation (issue 2332) against the real ledger. Runs when
// ELITEA_TEST_DATABASE_URL is set. The rule's clock is injected; no test
// sleeps.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func newIdleRotator(t *testing.T, pool *pgxpool.Pool, signer LinkSigner, now time.Time, cfg ...func(*IdleRotatorConfig)) *IdleRotator {
	t.Helper()
	c := IdleRotatorConfig{
		DB: pool, Ingester: NewIngester(IngesterConfig{Signer: signer}),
		Now: func() time.Time { return now },
	}
	for _, f := range cfg {
		f(&c)
	}
	r, err := NewIdleRotator(c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func headOf(t *testing.T, pool *pgxpool.Pool, partition string) (epoch, lastSeq int64) {
	partition = part(partition)
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT epoch, last_seq FROM elitea_runtime.security_signal_heads WHERE partition = $1`,
		partition).Scan(&epoch, &lastSeq); err != nil {
		t.Fatal(err)
	}
	return epoch, lastSeq
}

func rotateIdle(t *testing.T, r *IdleRotator) IdleRotation {
	t.Helper()
	res, err := r.Rotate(context.Background())
	if err != nil {
		t.Fatalf("idle rotation: %v", err)
	}
	return res
}

// An idle epoch closes at its boundary (a week for the platform partition, a
// calendar month for a project), not a second before; the new epoch holds
// only its link and is never rotated idle; the link is signed and the
// partition verifies.
func TestIdleRotationAtTheBoundary(t *testing.T) {
	for _, c := range []struct {
		name      string
		projectID int64
	}{{"platform, a week", 0}, {"project, a month", 51}} {
		t.Run(c.name, func(t *testing.T) {
			pool := newLedgerPool(t, 4)
			partition := PartitionFor(objectids.ProjectIDFromTestNumber(uint64(c.projectID)))
			first := linkedAppend(t, pool, linkKey, c.projectID, 0, time.Now())
			linkedAppend(t, pool, linkKey, c.projectID, 1, time.Now())
			boundary := EpochBoundary(partition, first.RecordedAt)
			if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, boundary.Add(-time.Second))); res.Rotated != 0 {
				t.Fatalf("rotated a second before the boundary: %+v", res)
			}
			if epoch, _ := headOf(t, pool, partition); epoch != 1 {
				t.Fatalf("epoch %d before the boundary", epoch)
			}
			if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, boundary)); res.Rotated != 1 {
				t.Fatalf("at the boundary: %+v", res)
			}
			if epoch, seq := headOf(t, pool, partition); epoch != 2 || seq != 1 {
				t.Fatalf("head after the idle rotation: %d/%d, want 2/1 (the link)", epoch, seq)
			}
			link := linkRowOf(t, pool, partition, 2)
			if link.canonical.Link.PrevLength != 2 || link.canonical.Link.Status != LinkStatusSigned {
				t.Fatalf("idle link: %+v", link.canonical.Link)
			}
			// An epoch holding only its link never rotates idle, however old.
			far := EpochBoundary(partition, EpochBoundary(partition, link.recordedAt))
			if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, far)); res.Rotated != 0 {
				t.Fatalf("a link-only epoch rotated idle: %+v", res)
			}
			if report := verifyPartition(t, pool, partition, linkKey); !report.Verified() ||
				!sameStarts(starts(report), StartGenesis, LinkSigned) {
				t.Fatalf("after the idle rotation: %+v", report)
			}
			// The next signal goes after the link.
			if row := linkedAppend(t, pool, linkKey, c.projectID, 2, link.recordedAt); row.Epoch != 2 || row.PartitionSeq != 2 {
				t.Fatalf("signal after the idle link at %d/%d", row.Epoch, row.PartitionSeq)
			}
		})
	}
	// A project partition does not rotate idle after a week.
	pool := newLedgerPool(t, 4)
	first := linkedAppend(t, pool, linkKey, 52, 0, time.Now())
	if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, first.RecordedAt.Add(8*24*time.Hour))); res.Rotated != 0 {
		t.Fatalf("a project partition rotated idle after eight days: %+v", res)
	}
}

// Two replicas rotating the same idle partitions at once: each epoch is
// rotated exactly once, with one link.
func TestIdleRotationTwoReplicasRotateOnce(t *testing.T) {
	pool := newLedgerPool(t, 12)
	var latest time.Time
	projects := []int64{61, 62, 63, 64, 65, 66}
	for _, p := range projects {
		row := linkedAppend(t, pool, linkKey, p, 0, time.Now())
		latest = row.RecordedAt
	}
	at := EpochBoundary(part("61"), latest).Add(time.Hour)
	results := make([]IdleRotation, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := newIdleRotator(t, pool, linkKey, at).Rotate(context.Background())
			if err != nil {
				t.Error(err)
			}
			results[i] = res
		}()
	}
	wg.Wait()
	if total := results[0].Rotated + results[1].Rotated; total != len(projects) {
		t.Fatalf("rotated %d epochs across the replicas, want %d: %+v", total, len(projects), results)
	}
	for _, p := range projects {
		partition := PartitionFor(objectids.ProjectIDFromTestNumber(uint64(p)))
		if n := countLinks(t, pool, partition, 2); n != 1 {
			t.Fatalf("partition %s: %d links", partition, n)
		}
		if epoch, seq := headOf(t, pool, partition); epoch != 2 || seq != 1 {
			t.Fatalf("partition %s head %d/%d", partition, epoch, seq)
		}
	}
}

// A writer that holds the head (an append that rotates the epoch, not yet
// committed) and the idle rotator: the head lock decides, the rotator skips
// the head, and the epoch is rotated exactly once.
func TestIdleRotationRacesAWrite(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	first := linkedAppend(t, pool, linkKey, 71, 0, time.Now())
	at := EpochBoundary(part("71"), first.RecordedAt)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appender := NewAppenderWith(AppenderConfig{Now: func() time.Time { return at }, Signer: linkKey})
	row, err := appender.Append(ctx, tx, testEntry(71, 1))
	if err != nil || row.Epoch != 2 || row.PartitionSeq != 2 {
		t.Fatalf("rotating append: %+v %v", row, err)
	}
	rotator := newIdleRotator(t, pool, linkKey, at)
	if res := rotateIdle(t, rotator); res.Rotated != 0 || res.Skipped != 1 {
		t.Fatalf("rotator while the writer holds the head: %+v", res)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res := rotateIdle(t, rotator); res.Rotated != 0 {
		t.Fatalf("rotator after the write rotated: %+v", res)
	}
	if n := countLinks(t, pool, "71", 2); n != 1 {
		t.Fatalf("%d links in epoch 2", n)
	}
	if report := verifyPartition(t, pool, "71", linkKey); !report.Verified() || len(report.Epochs) != 2 {
		t.Fatalf("after the race: %+v", report)
	}

	// The other order: the rotator rotates first, then the append finds the
	// fresh epoch and writes after the link, with no second rotation.
	pool = newLedgerPool(t, 4)
	first = linkedAppend(t, pool, linkKey, 72, 0, time.Now())
	at = EpochBoundary(part("72"), first.RecordedAt)
	if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, at)); res.Rotated != 1 {
		t.Fatalf("idle rotation first: %+v", res)
	}
	if row := linkedAppend(t, pool, linkKey, 72, 1, at); row.Epoch != 2 || row.PartitionSeq != 2 {
		t.Fatalf("append after the idle rotation at %d/%d", row.Epoch, row.PartitionSeq)
	}
}

// With the signing key missing the idle rotation still happens; the link is
// unsigned, counted, and never verified.
func TestIdleRotationWithoutASigningKey(t *testing.T) {
	pool := newLedgerPool(t, 4)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	first := linkedAppend(t, pool, nil, 0, 0, time.Now())
	ingester := NewIngester(IngesterConfig{Signer: failingSigner{}, Meter: meter})
	at := EpochBoundary(PlatformPartition, first.RecordedAt)
	rotator, err := NewIdleRotator(IdleRotatorConfig{DB: pool, Ingester: ingester, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	if res := rotateIdle(t, rotator); res.Rotated != 1 {
		t.Fatalf("idle rotation with the key missing: %+v", res)
	}
	if l := linkRowOf(t, pool, PlatformPartition, 2).canonical.Link; l.Status != LinkStatusUnsigned || l.Signature != "" {
		t.Fatalf("link with the key missing: %+v", l)
	}
	if got := linkCounts(t, reader); got["platform/unsigned"] != 1 {
		t.Fatalf("link counts %v", got)
	}
	if report := verifyPartition(t, pool, PlatformPartition, linkKey); report.Break != nil || report.Verified() {
		t.Fatalf("unsigned idle link: %+v", report)
	}
}

// Once an idle epoch is rotated and expired, the epoch sweeper's delete
// removes it, and the partition still verifies from the link.
func TestIdleRotatedEpochIsSweptOnceExpired(t *testing.T) {
	pool := newLedgerPool(t, 4)
	first := linkedAppend(t, pool, linkKey, 81, 0, time.Now())
	linkedAppend(t, pool, linkKey, 81, 1, time.Now())
	// Open, however old: the sweeper's delete function refuses it.
	backdate(t, pool, "81", 1, 500)
	if n := sweepDelete(t, pool, "81", 1, 1000); n != 0 {
		t.Fatalf("swept %d rows of the open epoch", n)
	}
	// Rows moved 500 days back: the boundary passed long ago.
	at := EpochBoundary(part("81"), first.RecordedAt.AddDate(0, 0, -500))
	if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, at)); res.Rotated != 1 {
		t.Fatalf("idle rotation: %+v", res)
	}
	if n := sweepDelete(t, pool, "81", 1, 1000); n != 2 {
		t.Fatalf("swept %d rows of the rotated epoch, want 2", n)
	}
	report := verifyPartition(t, pool, "81", linkKey)
	if !report.Verified() || len(report.Epochs) != 1 || report.Epochs[0].PrevPruned != PrunedWhole {
		t.Fatalf("after the sweep: %+v", report)
	}
	// The link-only epoch is left alone.
	if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, at.AddDate(1, 0, 0))); res.Rotated != 0 {
		t.Fatalf("link-only epoch rotated: %+v", res)
	}
}

// A project epoch that starts on 31 January closes on 3 March (the Go rule:
// UTC calendar month, AddDate normalisation), not on 28 February; the
// loose listing never makes the rotator rotate it early.
func TestIdleRotationMonthEnd(t *testing.T) {
	pool := newLedgerPool(t, 4)
	linkedAppend(t, pool, linkKey, 91, 0, time.Now())
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET recorded_at = '2027-01-31T12:00:00Z' WHERE partition = '00000000-0000-0000-0000-000000000091'`)
	start := time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC)
	if want := time.Date(2027, 3, 3, 12, 0, 0, 0, time.UTC); !EpochBoundary(part("91"), start).Equal(want) {
		t.Fatalf("boundary %v, want %v", EpochBoundary(part("91"), start), want)
	}
	for _, at := range []time.Time{time.Date(2027, 2, 28, 12, 0, 0, 0, time.UTC), time.Date(2027, 3, 3, 11, 59, 59, 0, time.UTC)} {
		if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, at)); res.Rotated != 0 || res.Skipped != 0 {
			t.Fatalf("at %v: %+v", at, res)
		}
	}
	if res := rotateIdle(t, newIdleRotator(t, pool, linkKey, time.Date(2027, 3, 3, 12, 0, 0, 0, time.UTC))); res.Rotated != 1 {
		t.Fatalf("at the boundary: %+v", res)
	}
}

// A pass reads every page: with a page of one, a head a writer holds is
// skipped and every other due partition is still rotated in the same pass.
func TestIdleRotationPagesPastASkippedHead(t *testing.T) {
	pool := newLedgerPool(t, 6)
	ctx := context.Background()
	var latest time.Time
	for _, p := range []int64{101, 102, 103, 104} {
		latest = linkedAppend(t, pool, linkKey, p, 0, time.Now()).RecordedAt
	}
	// The oldest candidate's head is held by an open transaction.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM elitea_runtime.security_signal_heads WHERE partition = '00000000-0000-0000-0000-000000000101' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	at := EpochBoundary(part("101"), latest).Add(time.Hour)
	res := rotateIdle(t, newIdleRotator(t, pool, linkKey, at, func(c *IdleRotatorConfig) { c.Batch = 1 }))
	if res.Rotated != 3 || res.Skipped != 1 {
		t.Fatalf("pass with a held head: %+v", res)
	}
}
