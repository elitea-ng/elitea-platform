package authstateretention

// The sweep against a real PostgreSQL holding the REAL tables: the statements
// read elitea-main's shared migrations 0117, 0153 and 0340, so a column
// rename there fails here instead of diverging. Runs when ELITEA_TEST_DATABASE_URL is set
// (CI sets it); skips otherwise.

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

var schemaFiles = []string{
	"../../../elitea-main/migrations/shared/0117_browser_sessions.sql",
	"../../../elitea-main/migrations/shared/0153_form_auth_state.sql",
	"../../../elitea-main/migrations/shared/0340_form_session_lifecycle.sql",
}

func newAuthStatePool(t *testing.T, files []string) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the auth state retention integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("elitea_authstate_retention_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatal(err)
	}
	config := admin.Config().Copy()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)")
		admin.Close()
	})
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Clean(file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	// The scheduler runs only on the converted catalog.
	if err := testpg.RetypeIDColumns(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func opaqueID(n int) string {
	raw := make([]byte, 32)
	raw[0], raw[1] = byte(n), byte(n>>8)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func attemptKey(n int) []byte {
	raw := make([]byte, 32)
	raw[0], raw[1] = byte(n), byte(n>>8)
	return raw
}

func TestSweepRemovesOnlyWhatIsPastRetention(t *testing.T) {
	pool := newAuthStatePool(t, schemaFiles)
	ctx := context.Background()
	// The token table of a database after shared 0375, so every step has its
	// table and Absent stays empty. Its own rows are TestSweepDeletesExpiredPurposeTokensOnly's.
	if _, err := pool.Exec(ctx, purposeTokenTable+`ALTER TABLE public.auth_core__token ADD COLUMN purpose text;`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	// For each table: one row past its grace (removed), one expired but
	// inside its grace (kept), one live (kept).
	pastForm := now.Add(-expiryGrace - time.Minute)
	insideForm := now.Add(-expiryGrace + time.Minute)
	live := now.Add(time.Hour)
	for index, expiresAt := range []time.Time{pastForm, insideForm, live} {
		exec(`INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at)
		      VALUES (encode(sha256(convert_to($1, 'UTF8')), 'hex'), '{}', $2)`,
			opaqueID(index), expiresAt)
		exec(`INSERT INTO elitea_auth.form_login_transactions
		          (id, provider, originating_session_hash, record, expires_at)
		      VALUES ($1, 'form', repeat('0', 64), '{}', $2)`, opaqueID(index), expiresAt)
		exec(`INSERT INTO elitea_auth.browser_attempt_windows (key, attempts, window_ends_at)
		      VALUES ($1, 1, $2)`, attemptKey(index), expiresAt)
	}
	pastBrowser := now.Add(-BrowserSessionGrace - time.Minute)
	insideBrowser := now.Add(-BrowserSessionGrace + time.Minute)
	for index, expiresAt := range []time.Time{pastBrowser, insideBrowser, live} {
		exec(`INSERT INTO elitea_auth.browser_sessions
		          (id, user_id, provider, expires_at, idle_timeout_seconds)
		      VALUES ($1, '00000000-0000-0000-0000-000000000001', 'oidc', $2, 0)`, opaqueID(index), expiresAt)
	}
	// A revoked session past its deadline goes too: revocation does not keep
	// a row beyond the grace.
	exec(`INSERT INTO elitea_auth.browser_sessions
	          (id, user_id, provider, expires_at, idle_timeout_seconds, revoked_at)
	      VALUES ($1, '00000000-0000-0000-0000-000000000001', 'saml', $2, 0, $3)`, opaqueID(9), pastBrowser, pastBrowser.Add(-time.Hour))

	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sweeper.now = func() time.Time { return now }
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"elitea_auth.form_sessions":           1,
		"elitea_auth.form_login_transactions": 1,
		"elitea_auth.browser_attempt_windows": 1,
		"elitea_auth.browser_sessions":        2,
	}
	for table, count := range want {
		if stats.Deleted[table] != count {
			t.Fatalf("deleted from %s = %d, want %d (stats %+v)", table, stats.Deleted[table], count, stats)
		}
	}
	if !stats.Drained || len(stats.Absent) != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	for table, remaining := range map[string]int{
		"form_sessions": 2, "form_login_transactions": 2, "browser_attempt_windows": 2, "browser_sessions": 2,
	} {
		var count int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM elitea_auth."+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != remaining {
			t.Fatalf("%s keeps %d rows, want %d", table, count, remaining)
		}
	}

	// A second pass finds nothing.
	again, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for table, count := range again.Deleted {
		if count != 0 {
			t.Fatalf("second pass deleted %d from %s", count, table)
		}
	}
}

// A backlog larger than one batch is drained in batches within a pass, and a
// backlog larger than the pass ceiling is reported as not drained.
func TestSweepDrainsInBatchesAndReportsTheCeiling(t *testing.T) {
	pool := newAuthStatePool(t, schemaFiles)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_attempt_windows (key, attempts, window_ends_at)
		SELECT sha256(int4send(n)), 1, $1 FROM generate_series(1, 25) AS n`,
		now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	capped, err := New(pool, func(context.Context) bool { return false },
		Config{BatchSize: 10, MaxBatchesPerPass: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := capped.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted["elitea_auth.browser_attempt_windows"] != 20 || stats.Drained {
		t.Fatalf("capped pass = %+v, want 20 deleted and not drained", stats)
	}
	stats, err = capped.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted["elitea_auth.browser_attempt_windows"] != 5 || !stats.Drained {
		t.Fatalf("second pass = %+v, want the last 5 and drained", stats)
	}
}

// The scheduler can start before elitea-main applies 0153. The tables it
// does not find are skipped and named, and the pass still sweeps the rest.
func TestSweepSkipsTablesTheDatabaseDoesNotHaveYet(t *testing.T) {
	pool := newAuthStatePool(t, schemaFiles[:1])
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
		VALUES ($1, '00000000-0000-0000-0000-000000000001', 'oidc', now() - interval '2 days', 0)`, opaqueID(1)); err != nil {
		t.Fatal(err)
	}
	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Three Form tables and auth_core__token (elitea-main's own baseline).
	if len(stats.Absent) != 4 || stats.Deleted["elitea_auth.browser_sessions"] != 1 {
		t.Fatalf("stats = %+v, want four absent tables and one swept session", stats)
	}
}

// ADR-0058 E10.3b (issue 3290): an expired Form session row that still owes a
// session audit event stays, however far past its grace, until elitea-main's
// lifecycle relay has marked both its start and its end. A row without a
// person owes nothing and goes as before.
func TestSweepKeepsFormRowsThatOweAnAuditEvent(t *testing.T) {
	pool := newAuthStatePool(t, schemaFiles)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	past := now.Add(-expiryGrace - time.Hour)
	rows := []struct {
		user       any
		ended      bool
		startMark  bool
		endMark    bool
		deleteable bool
	}{
		{user: nil, deleteable: true},                                                                            // pre-login
		{user: objectids.UserIDFromTestNumber(7), deleteable: false},                                             // start and end owed
		{user: objectids.UserIDFromTestNumber(7), startMark: true, deleteable: false},                            // expiry not yet stamped
		{user: objectids.UserIDFromTestNumber(7), ended: true, startMark: true, deleteable: false},               // end owed
		{user: objectids.UserIDFromTestNumber(7), ended: true, endMark: true, deleteable: false},                 // start owed
		{user: objectids.UserIDFromTestNumber(7), ended: true, startMark: true, endMark: true, deleteable: true}, // fully recorded
	}
	for index, row := range rows {
		if _, err := pool.Exec(ctx, `
			INSERT INTO elitea_auth.form_sessions
			    (id_hash, record, expires_at, user_id, ended_at, end_reason, start_audited_at, end_audited_at)
			VALUES (encode(sha256(convert_to($1, 'UTF8')), 'hex'), '{}', $2, $3,
			        CASE WHEN $4::boolean THEN $2::timestamptz END,
			        CASE WHEN $4::boolean THEN 'absolute' END,
			        CASE WHEN $5::boolean THEN $2::timestamptz END,
			        CASE WHEN $6::boolean THEN $2::timestamptz END)`,
			opaqueID(index), past, row.user, row.ended, row.startMark, row.endMark); err != nil {
			t.Fatalf("insert row %d: %v", index, err)
		}
	}
	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sweeper.now = func() time.Time { return now }
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := stats.Deleted["elitea_auth.form_sessions"]; got != 2 {
		t.Fatalf("deleted Form rows = %d, want 2 (the pre-login row and the recorded one)", got)
	}
	for index, row := range rows {
		var present bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM elitea_auth.form_sessions
			               WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex'))`,
			opaqueID(index)).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present == row.deleteable {
			t.Errorf("row %d (%+v): present=%v", index, row, present)
		}
	}
}

// On a database where elitea-main has not applied 0340 yet, the Form rows
// have no marks to wait for: the sweep deletes expired rows as before.
func TestSweepDeletesFormRowsOfADatabaseWithoutTheMarks(t *testing.T) {
	pool := newAuthStatePool(t, schemaFiles[:2])
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at)
		VALUES (encode(sha256(convert_to($1, 'UTF8')), 'hex'), '{}', now() - interval '2 hours')`,
		opaqueID(1)); err != nil {
		t.Fatal(err)
	}
	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted["elitea_auth.form_sessions"] != 1 {
		t.Fatalf("stats = %+v, want the expired Form row swept", stats)
	}
}

// purposeTokenTable is auth_core__token as the converted database has
// the columns this step reads; shared 0375 adds purpose to it.
const purposeTokenTable = `
CREATE TABLE public.auth_core__token (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    uuid varchar(36) UNIQUE,
    expires timestamp without time zone,
    user_id uuid,
    name text,
    secret_hash bytea
);`

// Issue 2961: the platform mints a short-lived token per run and per
// callback. An expired one goes after its grace, with the rows that name
// it; a person's token (purpose NULL), however long expired, and a purpose
// token still inside its grace stay. A database before 0375 has no purpose
// column and nothing is deleted.
func TestSweepDeletesExpiredPurposeTokensOnly(t *testing.T) {
	pool := newAuthStatePool(t, nil)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, purposeTokenTable); err != nil {
		t.Fatal(err)
	}
	sweeper, err := New(pool, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__token (uuid, expires, user_id, name)
VALUES ('before-0375', now() - interval '30 days', '00000000-0000-0000-0000-000000000001', 'old')`); err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted["public.auth_core__token"] != 0 {
		t.Fatalf("a database before 0375 lost %d tokens", stats.Deleted["public.auth_core__token"])
	}

	for _, statement := range []string{
		`ALTER TABLE public.auth_core__token ADD COLUMN purpose text`,
		`CREATE SCHEMA elitea_identity`,
		`CREATE TABLE elitea_identity.token_project_binding (token_id uuid PRIMARY KEY, project_id uuid)`,
		`INSERT INTO public.auth_core__token (uuid, expires, user_id, name, secret_hash, purpose) VALUES
		    ('run-expired',    now() - interval '2 days', '00000000-0000-0000-0000-000000000001', 'Platform: run', '\x00', 'run'),
		    ('callback-old',   now() - interval '3 days', '00000000-0000-0000-0000-000000000001', 'x callback (project 7)', '\x00', 'callback'),
		    ('run-in-grace',   now() - interval '1 hour', '00000000-0000-0000-0000-000000000001', 'Platform: run', '\x00', 'run'),
		    ('run-live',       now() + interval '1 hour', '00000000-0000-0000-0000-000000000001', 'Platform: run', '\x00', 'run'),
		    ('person-expired', now() - interval '30 days', '00000000-0000-0000-0000-000000000001', 'mine', '\x00', NULL)`,
		`INSERT INTO elitea_identity.token_project_binding (token_id, project_id)
		    SELECT id, '00000000-0000-0000-0000-000000000007'::uuid FROM public.auth_core__token WHERE uuid IN ('callback-old', 'run-live')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	stats, err = sweeper.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted["public.auth_core__token"] != 2 {
		t.Fatalf("deleted %d purpose tokens, want 2", stats.Deleted["public.auth_core__token"])
	}
	rows, err := pool.Query(ctx, `SELECT uuid FROM public.auth_core__token ORDER BY uuid`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"before-0375", "person-expired", "run-in-grace", "run-live"}
	if fmt.Sprint(left) != fmt.Sprint(want) {
		t.Fatalf("tokens left = %v, want %v", left, want)
	}
	var bindings int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_identity.token_project_binding`).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if bindings != 1 {
		t.Fatalf("bindings left = %d, want only the live token's", bindings)
	}
}
