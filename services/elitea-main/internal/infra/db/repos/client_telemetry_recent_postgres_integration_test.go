package repos

// The recent window of client error reports never holds more than 5 000
// rows or a row older than 7 days (ADR-0058 E9.1c, issue 2698, shared
// 0347), and ClearUsers removes exactly the named users' rows. Built from
// the full migration history; runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func clientTelemetryEntry(userID objectids.UserID) ClientTelemetryRecentEntry {
	return ClientTelemetryRecentEntry{
		ReceivedAt: time.Now(), ClientKind: "web", AppVersion: "1.2.3", Platform: "web",
		ErrorClass: "TypeError", Message: "x is undefined", Route: "/agents/:id",
		SupportReference: strings.Repeat("ab", 16), UserID: userID,
	}
}

func clientTelemetryCount(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.client_telemetry_recent WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatalf("count the window: %v", err)
	}
	return n
}

// seedClientTelemetryRows writes n rows straight to the table, received
// `age` ago, one second apart (older rows first).
func seedClientTelemetryRows(t *testing.T, pool *pgxpool.Pool, n int, age time.Duration, userID int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.client_telemetry_recent
    (received_at, client_kind, app_version, platform, error_class, message, user_id)
SELECT now() - ($2::double precision * interval '1 second') - ((($1 - g)) * interval '1 second'),
       'web', '1.0.0', 'web', 'Error', 'seeded', $3
  FROM generate_series(1, $1) AS g`, n, age.Seconds(), objectids.UserIDFromTestNumber(uint64(userID))); err != nil {
		t.Fatalf("seed the window: %v", err)
	}
}

func TestClientTelemetryRecentNeverExceedsFiveThousandRows(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store := NewClientTelemetryRecent(pool)

	// A full window: 5 000 rows of the last hour.
	seedClientTelemetryRows(t, pool, ClientTelemetryRecentMaxRows, time.Hour, 7)
	var oldestBefore int64
	if err := pool.QueryRow(ctx, `SELECT id FROM elitea_runtime.client_telemetry_recent
		ORDER BY received_at, id LIMIT 1`).Scan(&oldestBefore); err != nil {
		t.Fatal(err)
	}

	trimmed, err := store.Insert(ctx, clientTelemetryEntry(objectids.UserIDFromTestNumber(8)))
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if trimmed != 1 {
		t.Fatalf("the insert into a full window trimmed %d rows, want 1", trimmed)
	}
	if got := clientTelemetryCount(t, pool, "true"); got != ClientTelemetryRecentMaxRows {
		t.Fatalf("the window holds %d rows, want %d", got, ClientTelemetryRecentMaxRows)
	}
	if got := clientTelemetryCount(t, pool, "id = $1", oldestBefore); got != 0 {
		t.Fatal("the oldest row survived: the trim must delete the oldest first")
	}
	if got := clientTelemetryCount(t, pool, "user_id = '00000000-0000-0000-0000-000000000008'"); got != 1 {
		t.Fatalf("the new row is not in the window (%d)", got)
	}
	var route, reference string
	if err := pool.QueryRow(ctx, `SELECT route_template, support_reference
		FROM elitea_runtime.client_telemetry_recent WHERE user_id = '00000000-0000-0000-0000-000000000008'`).Scan(&route, &reference); err != nil {
		t.Fatal(err)
	}
	if route != "/agents/:id" || reference != strings.Repeat("ab", 16) {
		t.Fatalf("stored route %q, reference %q", route, reference)
	}
}

func TestClientTelemetryRecentConcurrentInsertsKeepTheCap(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store := NewClientTelemetryRecent(pool)
	seedClientTelemetryRows(t, pool, ClientTelemetryRecentMaxRows-5, time.Hour, 7)

	const writers = 20
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func(user objectids.UserID) {
			defer wg.Done()
			if _, err := store.Insert(ctx, clientTelemetryEntry(user)); err != nil {
				errs <- err
			}
		}(objectids.UserIDFromTestNumber(uint64(100 + i)))
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent insert: %v", err)
	}
	if got := clientTelemetryCount(t, pool, "true"); got != ClientTelemetryRecentMaxRows {
		t.Fatalf("after concurrent inserts the window holds %d rows, want %d", got, ClientTelemetryRecentMaxRows)
	}
}

func TestClientTelemetryRecentDropsRowsOlderThanSevenDays(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := NewClientTelemetryRecent(pool)

	seedClientTelemetryRows(t, pool, 3, ClientTelemetryRecentMaxAge+time.Hour, 7)
	seedClientTelemetryRows(t, pool, 2, ClientTelemetryRecentMaxAge-time.Hour, 9)

	trimmed, err := store.Insert(ctx, clientTelemetryEntry(objectids.UserIDFromTestNumber(8)))
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if trimmed != 3 {
		t.Fatalf("trimmed %d rows, want the 3 older than 7 days", trimmed)
	}
	if got := clientTelemetryCount(t, pool, "received_at < now() - interval '7 days'"); got != 0 {
		t.Fatalf("%d rows older than 7 days survived", got)
	}
	if got := clientTelemetryCount(t, pool, "true"); got != 3 {
		t.Fatalf("the window holds %d rows, want 3 (two within 7 days and the new one)", got)
	}
}

func TestClientTelemetryRecentClearUsersRemovesOnlyThoseUsers(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := NewClientTelemetryRecent(pool)
	for _, user := range []objectids.UserID{objectids.UserIDFromTestNumber(1), objectids.UserIDFromTestNumber(2), objectids.UserIDFromTestNumber(3)} {
		for range 2 {
			if _, err := store.Insert(ctx, clientTelemetryEntry(user)); err != nil {
				t.Fatalf("insert: %v", err)
			}
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if err := store.ClearUsers(ctx, tx, []objectids.UserID{objectids.UserIDFromTestNumber(1), objectids.UserIDFromTestNumber(3), {}, {}}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("clear: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := clientTelemetryCount(t, pool, "user_id IN ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000003')"); got != 0 {
		t.Fatalf("%d entries of the cleared users remain", got)
	}
	if got := clientTelemetryCount(t, pool, "user_id = '00000000-0000-0000-0000-000000000002'"); got != 2 {
		t.Fatalf("the other user's entries = %d, want 2", got)
	}

	if err := store.ClearUsers(ctx, nil, []objectids.UserID{objectids.UserIDFromTestNumber(2)}); err == nil {
		t.Fatal("ClearUsers without a transaction must fail")
	}
	if _, err := store.Insert(ctx, clientTelemetryEntry(objectids.UserID{})); err == nil {
		t.Fatal("an entry with no user must be refused")
	}
}
