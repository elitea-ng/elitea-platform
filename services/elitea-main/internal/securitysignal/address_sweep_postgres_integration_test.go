package securitysignal

// The address sweeper (ADR-0058 E7.4, issue 2432, shared 0311) against a
// real PostgreSQL: rows older than the delay hold a /24 or a /48 and the
// chain and the signed epoch links still verify; younger rows keep their
// clear key; the sweep touches only the side column, is idempotent, never
// widens, shares the rows between two sweepers, skips the rows of a pinned
// epoch until the hold is released, and erasure still nulls a held row.
// Switching the export to full addresses raises platform.sink_changed;
// switching back raises nothing. Runs when ELITEA_TEST_DATABASE_URL is set.
// No test sleeps: old rows are made old by moving recorded_at back with the
// triggers off.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func newTestAddressSweeper(t *testing.T, pool *pgxpool.Pool, batch int) *AddressSweeper {
	t.Helper()
	s, err := NewAddressSweeper(AddressSweeperConfig{
		DB: pool, Delay: 24 * time.Hour, Batch: batch, MaxBatches: 1000,
		LongestRuleWindow: func() time.Duration { return 24 * time.Hour },
		Meter:             noop.NewMeterProvider().Meter("test"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sweepAddresses(t *testing.T, s *AddressSweeper) AddressSweepResult {
	t.Helper()
	res, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	return res
}

func setClientKey(t *testing.T, pool *pgxpool.Pool, id int64, key string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.security_signals SET client_key = $2 WHERE id = $1`, id, key); err != nil {
		t.Fatal(err)
	}
}

func backdateRows(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, hours int) {
	partition = part(partition)
	t.Helper()
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals
   SET recorded_at = recorded_at - make_interval(hours => $3)
 WHERE partition = $1 AND epoch = $2`, partition, epoch, hours)
}

// clientKeysOf maps row id to client key ("" for NULL) for a partition's
// rows that are not epoch links.
func clientKeysOf(t *testing.T, pool *pgxpool.Pool, partition string) map[int64]string {
	partition = part(partition)
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT id, coalesce(client_key, '') FROM elitea_runtime.security_signals
 WHERE partition = $1 AND signal_type <> 'chain.epoch_link'`, partition)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			id  int64
			key string
		)
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatal(err)
		}
		out[id] = key
	}
	return out
}

func rowIDs(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) []int64 {
	partition = part(partition)
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT id FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND signal_type <> 'chain.epoch_link' ORDER BY id`, partition, epoch)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// AC: after the window the clear key holds a /24 or a /48, both families,
// younger rows keep theirs, and the chain with its signed epoch links still
// verifies. The sweep is idempotent and never widens.
func TestAddressSweepTruncatesOldRowsAndTheChainStillVerifies(t *testing.T) {
	pool := newLedgerPool(t, 4)
	threeEpochs(t, pool, linkKey, 41) // epochs 1 (3 rows), 2 (2) and 3 (1)
	one, two, three := rowIDs(t, pool, "41", 1), rowIDs(t, pool, "41", 2), rowIDs(t, pool, "41", 3)
	if len(one) != 3 || len(two) != 2 || len(three) != 1 {
		t.Fatalf("epochs hold %d, %d, %d rows", len(one), len(two), len(three))
	}
	// Epochs 1 and 2 are sealed and older than the delay; epoch 3 is young.
	setClientKey(t, pool, one[1], "2001:db8:1:2::/64")
	setClientKey(t, pool, one[2], "::ffff:198.51.100.7")
	setClientKey(t, pool, two[0], "10.1.0.0/16") // wider than a /24: dropped, never kept wide
	setClientKey(t, pool, two[1], "2001:db8:9::/48")
	setClientKey(t, pool, three[0], "2001:db8:7:8::/64")
	backdateRows(t, pool, "41", 1, 49)
	backdateRows(t, pool, "41", 2, 25)

	sweeper := newTestAddressSweeper(t, pool, 100)
	if res := sweepAddresses(t, sweeper); res.Truncated != 3 || res.Dropped != 1 {
		t.Fatalf("first sweep: %+v, want 3 truncated (the /48 is already final) and 1 dropped", res)
	}
	want := map[int64]string{
		one[0]: "203.0.113.0/24", one[1]: "2001:db8:1::/48", one[2]: "198.51.100.0/24",
		two[0]: "", two[1]: "2001:db8:9::/48",
		three[0]: "2001:db8:7:8::/64",
	}
	if got := clientKeysOf(t, pool, "41"); !sameKeys(got, want) {
		t.Fatalf("keys after the sweep %v, want %v", got, want)
	}
	if report := verifyPartition(t, pool, "41", linkKey); !report.Verified() ||
		!sameStarts(starts(report), StartGenesis, LinkSigned, LinkSigned) {
		t.Fatalf("the chain or a signed epoch link no longer verifies: %+v", report)
	}

	// Idempotent: a second sweep finds nothing and changes nothing.
	if res := sweepAddresses(t, sweeper); res != (AddressSweepResult{}) {
		t.Fatalf("second sweep: %+v", res)
	}
	if got := clientKeysOf(t, pool, "41"); !sameKeys(got, want) {
		t.Fatalf("keys after the second sweep %v", got)
	}

	// The young row is truncated once it is older than the delay, and the
	// chain still verifies.
	backdateRows(t, pool, "41", 3, 25)
	if res := sweepAddresses(t, sweeper); res.Truncated != 1 {
		t.Fatalf("third sweep: %+v", res)
	}
	if got := clientKeysOf(t, pool, "41")[three[0]]; got != "2001:db8:7::/48" {
		t.Fatalf("the third epoch's key is %q", got)
	}
	if report := verifyPartition(t, pool, "41", linkKey); !report.Verified() {
		t.Fatalf("after the third sweep: %+v", report)
	}
}

func sameKeys(got, want map[int64]string) bool {
	if len(got) != len(want) {
		return false
	}
	for id, k := range want {
		if got[id] != k {
			return false
		}
	}
	return true
}

// AC: the sweep's statement writes the side column only; the same
// statement naming a chained column is refused by the trigger.
func TestAddressSweepTouchesOnlyTheSideColumn(t *testing.T) {
	pool := newLedgerPool(t, 4)
	row := appendMany(t, pool, 3, 1, 1)[0]
	ctx := context.Background()
	widened := strings.Replace(updateAddressBatchSQL, "SET client_key = v.client_key",
		"SET client_key = v.client_key, severity = 'info'", 1)
	if widened == updateAddressBatchSQL {
		t.Fatal("the statement was not rewritten")
	}
	_, err := pool.Exec(ctx, widened, []int64{row.ID}, []*string{ptr("203.0.113.0/24")})
	if err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("an UPDATE of a chained column was not refused: %v", err)
	}
	if _, err := pool.Exec(ctx, updateAddressBatchSQL, []int64{row.ID}, []*string{ptr("203.0.113.0/24")}); err != nil {
		t.Fatalf("the sweep's own statement was refused: %v", err)
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000003", 1); report.Break != nil {
		t.Fatalf("the chain broke: %v", report.Break)
	}
}

func ptr(s string) *string { return &s }

// The PostgreSQL pattern of the partial index agrees with the Go form on
// the canonical and the near-canonical keys, and the sweep's select reads
// the partial index.
func TestTheSweepPredicateMatchesInPostgres(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	keys := []string{"203.0.113.0/24", "203.0.113.7", "203.0.113.7/24", "010.0.0.0/24", "2001:db8:1::/48",
		"2001:db8:1:2::/64", "2001:db8:1:2::/48", "::/48", "0:0:1::/48", "unknown", "10.1.0.0/16"}
	for _, k := range keys {
		var pending bool
		if err := pool.QueryRow(ctx, `SELECT $1::text !~ '`+truncatedClientKeyPattern+`'`, k).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == IsTruncatedClientKey(k) {
			t.Errorf("%q: pending in PostgreSQL %v, truncated in Go %v", k, pending, IsTruncatedClientKey(k))
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN `+selectAddressBatchSQL, time.Now(), 10, nil, int64(0))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "security_signals_address_pending") {
		t.Fatalf("the sweep does not read the partial index:\n%s", strings.Join(plan, "\n"))
	}
}

// AC: two sweepers at once share the rows: every row is truncated exactly
// once (the counts add up to the rows), and a later sweep finds nothing.
func TestTwoAddressSweepersShareTheRowsOnce(t *testing.T) {
	pool := newLedgerPool(t, 16)
	const n = 240
	appendMany(t, pool, 5, n, 40)
	backdateRows(t, pool, "5", 1, 48)

	a, b := newTestAddressSweeper(t, pool, 7), newTestAddressSweeper(t, pool, 7)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		total  AddressSweepResult
		failed error
	)
	for _, s := range []*AddressSweeper{a, b, a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.Sweep(context.Background())
			mu.Lock()
			defer mu.Unlock()
			total.Truncated += res.Truncated
			total.Dropped += res.Dropped
			if err != nil && failed == nil {
				failed = err
			}
		}()
	}
	wg.Wait()
	if failed != nil {
		t.Fatal(failed)
	}
	if total.Truncated != n || total.Dropped != 0 {
		t.Fatalf("the sweepers truncated %+v, want each of %d rows once", total, n)
	}
	for id, k := range clientKeysOf(t, pool, "5") {
		if k != "203.0.113.0/24" {
			t.Fatalf("row %d holds %q", id, k)
		}
	}
	if res := sweepAddresses(t, a); res != (AddressSweepResult{}) {
		t.Fatalf("a later sweep: %+v", res)
	}
}

// A held row is not truncated while its epoch is pinned and is truncated on
// the first sweep after the release; erasure nulls a held person's keys.
func TestAddressSweepWaitsForAHoldAndErasureDoesNot(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	ctx := context.Background()

	held := addressedInput(TypeAuthzDenied, objectids.UserIDFromTestNumber(3301), "198.51.100.1")
	ingestOne(t, pool, ing, held)
	neighbour := addressedInput(TypeAuthzDenied, objectids.UserIDFromTestNumber(3302), "2001:db8:5:6::/64")
	neighbourRow, _ := ingestOne(t, pool, ing, neighbour)
	backdateRows(t, pool, neighbourRow.Partition, neighbourRow.Epoch, 48)

	hold := placeHold(t, pool, "user", 0, 0, 3301)
	if !pinned(t, pool, neighbourRow.Partition, neighbourRow.Epoch) {
		t.Fatal("the user hold does not pin the epoch")
	}
	sweeper := newTestAddressSweeper(t, pool, 100)
	if res := sweepAddresses(t, sweeper); res != (AddressSweepResult{}) {
		t.Fatalf("a sweep under the hold: %+v", res)
	}
	if k := clientKeyOf(t, pool, neighbour.EventID); k == nil || *k != "2001:db8:5:6::/64" {
		t.Fatalf("a row of the pinned epoch was changed: %v", k)
	}

	// Erasure of the held person still nulls the clear key.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Delete(ctx, tx, objectids.UserIDFromTestNumber(3301)) }); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if k := clientKeyOf(t, pool, held.EventID); k != nil {
		t.Fatalf("erasure left the held person's key %q", *k)
	}

	releaseHold(t, pool, hold)
	if res := sweepAddresses(t, sweeper); res.Truncated != 1 {
		t.Fatalf("the first sweep after the release: %+v", res)
	}
	if k := clientKeyOf(t, pool, neighbour.EventID); k == nil || *k != "2001:db8:5::/48" {
		t.Fatalf("after the release: %v", k)
	}
	if report := verifyEpoch(t, pool, neighbourRow.Partition, neighbourRow.Epoch); report.Break != nil {
		t.Fatalf("the chain broke: %v", report.Break)
	}
}

func addressConfigChange(widen bool) securityaudit.SecurityEvent {
	e := securityaudit.SecurityEvent{
		Type: securityaudit.TypeConfigChanged, Action: "config.security_signals.changed", Effect: securityaudit.EffectAllow,
		PrincipalRef: "7", ResourceType: "platform_config", ResourceID: "platform_config:security_signals",
		Reasons: []string{"key:address_truncation"},
	}
	if widen {
		securityaudit.MarkSinkWidened(&e, SinkChangeAddressFull)
	}
	return e
}

// AC: switching to full addresses is a config.changed event and raises
// platform.sink_changed at high; switching back raises no signal.
func TestSwitchingToFullAddressesRaisesSinkChanged(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))

	id := appendEvent(t, pool, addressConfigChange(true))
	got := signalsOf(t, pool, TypeSinkChanged)
	if len(got) != 1 || got[0].Severity != SeverityHigh || !hasLabel(got[0], LabelChange+SinkChangeAddressFull) ||
		!hasLabel(got[0], LabelAuditEvent+id) {
		t.Fatalf("switching to full raised %+v, want one high platform.sink_changed", got)
	}
	appendEvent(t, pool, addressConfigChange(false))
	if got := signalsOf(t, pool, TypeSinkChanged); len(got) != 1 {
		t.Fatalf("switching back raised a signal: %d rows", len(got))
	}
}

// Review finding: a sweep reads bounded slices from a cursor, so a held
// backlog older than every free row never stalls the sweep. With one slice
// of 5 rows per sweep and 30 held rows ahead of 10 free ones, the free rows
// are truncated within the sweeps it takes to walk past the held ones, and
// the held rows stay clear.
func TestAddressSweepWalksPastAHeldBacklog(t *testing.T) {
	pool := newLedgerPool(t, 4)
	appendMany(t, pool, 7, 30, 30)
	appendMany(t, pool, 8, 10, 10)
	backdateRows(t, pool, "7", 1, 72)
	backdateRows(t, pool, "8", 1, 48)
	hold := placeHold(t, pool, "project", 7, 0, 0)
	if !pinned(t, pool, "7", 1) {
		t.Fatal("the project hold does not pin the epoch")
	}

	s, err := NewAddressSweeper(AddressSweeperConfig{
		DB: pool, Delay: 24 * time.Hour, Batch: 5, MaxBatches: 1,
		Meter: noop.NewMeterProvider().Meter("test"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var total AddressSweepResult
	// 30 held rows are 6 slices, the 10 free rows 2 more; a short slice
	// then ends the walk.
	for range 9 {
		res := sweepAddresses(t, s)
		total.Truncated += res.Truncated
		total.Dropped += res.Dropped
	}
	if total.Truncated != 10 || total.Dropped != 0 {
		t.Fatalf("the sweeps truncated %+v, want the 10 free rows", total)
	}
	for id, k := range clientKeysOf(t, pool, "8") {
		if !IsTruncatedClientKey(k) {
			t.Fatalf("free row %d still holds a clear key", id)
		}
	}
	for id, k := range clientKeysOf(t, pool, "7") {
		if IsTruncatedClientKey(k) {
			t.Fatalf("held row %d was truncated", id)
		}
	}

	// After the release the cursor has started again at the oldest row,
	// so the next sweeps truncate the formerly held rows.
	releaseHold(t, pool, hold)
	total = AddressSweepResult{}
	for range 7 {
		total.Truncated += sweepAddresses(t, s).Truncated
	}
	if total.Truncated != 30 {
		t.Fatalf("after the release the sweeps truncated %d rows, want 30", total.Truncated)
	}
}
