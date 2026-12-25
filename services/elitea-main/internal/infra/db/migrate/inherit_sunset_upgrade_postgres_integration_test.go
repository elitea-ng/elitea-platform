package migrate_test

// Shared 0396 (issue 2548, ADR-0059 R4.2): the end of `inherit` on personal
// access tokens. Every row that says `inherit` becomes `none`; `scoped` and
// `none` rows are untouched; an `inherit` notice still waiting in the outbox
// is deleted and one already sent stays; a second run changes nothing; a
// database without the token table is left alone. The CHECK constraint keeps
// admitting `inherit`, so a replica of the previous release can still write
// during a rolling upgrade, and a row it writes resolves nothing.
//
// Each test builds a database from 001_initial.sql and the shared corpus
// WITHOUT 0396 (the helpers of the 0265 upgrade tests), seeds rows the way
// the release before wrote them, and upgrades with the production runner.
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const inheritSunsetFile = "0396_end_of_inherit_tokens.sql"

// newDatabaseBefore0396 is 001_initial.sql plus the shared corpus before 0396.
func newDatabaseBefore0396(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newTokenAdminAccessDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	corpus := beforeFile{FS: platformmigrations.Files, first: inheritSunsetFile}
	if err := migrate.New(pool, corpus).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus before %s: %v", inheritSunsetFile, err)
	}
	if !hasColumn(t, pool, "admin_access") {
		t.Fatal("premise: the corpus before 0396 has no auth_core__token.admin_access")
	}
	return pool
}

// writeAccess sets the access of a token the way a token write does.
func writeAccess(t *testing.T, pool *pgxpool.Pool, tokenID int32, access string, scopes ...string) {
	t.Helper()
	if scopes == nil {
		scopes = []string{}
	}
	mustExec(t, pool, `UPDATE public.auth_core__token SET admin_access = $2, admin_scopes = $3::text[] WHERE id = $1`,
		tokenID, access, scopes)
}

type inheritFixture struct {
	administrator int32
	inherit       int32
	inheritTwo    int32
	scoped        int32
	none          int32
	deviceAnchor  int32
}

func seedInheritTokens(t *testing.T, pool *pgxpool.Pool) inheritFixture {
	t.Helper()
	var f inheritFixture
	f.administrator = newUser(t, pool, "inherit-sunset-admin@example.test", "admin")
	f.inherit = createPreviousReleasePAT(t, pool, f.administrator, "ci")
	f.inheritTwo = createPreviousReleasePAT(t, pool, f.administrator, "backup")
	f.scoped = createPreviousReleasePAT(t, pool, f.administrator, "scoped")
	f.none = createPreviousReleasePAT(t, pool, f.administrator, "none")
	f.deviceAnchor = createPreviousReleaseNativeSession(t, pool, f.administrator)
	writeAccess(t, pool, f.inherit, "inherit")
	writeAccess(t, pool, f.inheritTwo, "inherit")
	writeAccess(t, pool, f.scoped, "scoped", "admin.auth.users", "admin.auth.users.view")
	writeAccess(t, pool, f.none, "none")
	writeAccess(t, pool, f.deviceAnchor, "inherit")
	return f
}

func assertUntouchedAfterTheUpgrade(t *testing.T, pool *pgxpool.Pool, f inheritFixture) {
	t.Helper()
	for what, id := range map[string]int32{"the first inherit token": f.inherit, "the second inherit token": f.inheritTwo,
		"an anchor row that says inherit": f.deviceAnchor} {
		if got := readAdminAccess(t, pool, id); got.access != "none" || len(got.scopes) != 0 {
			t.Errorf("%s: admin_access %q, admin_scopes %v after the upgrade; want none and empty", what, got.access, got.scopes)
		}
	}
	if got := readAdminAccess(t, pool, f.scoped); got.access != "scoped" ||
		strings.Join(got.scopes, ",") != "admin.auth.users,admin.auth.users.view" {
		t.Errorf("the scoped token: admin_access %q, admin_scopes %v after the upgrade; want it unchanged", got.access, got.scopes)
	}
	assertNone(t, pool, "the none token", f.none)
}

// Every `inherit` token ends the moment the release starts, with no notice
// period (the sunset was brought forward, ADR-0059 amendment); a scoped and a
// none token are untouched.
func TestInheritSunsetEndsEveryInheritTokenAndNothingElse(t *testing.T) {
	pool := newDatabaseBefore0396(t)
	f := seedInheritTokens(t, pool)
	upgrade(t, pool)
	assertUntouchedAfterTheUpgrade(t, pool, f)
}

// The notice to the owners (R3.15b) has no purpose left: a notice still
// waiting in the outbox is deleted, one already sent stays as history.
func TestInheritSunsetDeletesTheUnsentInheritNoticeOnly(t *testing.T) {
	pool := newDatabaseBefore0396(t)
	owner := newUser(t, pool, "inherit-notice-owner@example.test", "admin")
	const insert = `
INSERT INTO elitea_auth.admin_access_notices
    (kind, recipient_user_id, recipient_email, detail, dedupe_key, created_at, next_attempt_at, sent_at)
VALUES ($1, $2, 'inherit-notice-owner@example.test', '{}'::jsonb, $3, now(), now(), $4)`
	mustExec(t, pool, insert, "inherit_token", owner, "inherit_token:waiting", nil)
	mustExec(t, pool, insert, "inherit_token", owner, "inherit_token:sent", time.Now().UTC())
	upgrade(t, pool)
	var waiting, sent int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FILTER (WHERE sent_at IS NULL), count(*) FILTER (WHERE sent_at IS NOT NULL)
FROM elitea_auth.admin_access_notices WHERE kind = 'inherit_token'`).Scan(&waiting, &sent); err != nil {
		t.Fatal(err)
	}
	if waiting != 0 || sent != 1 {
		t.Errorf("after the upgrade %d unsent and %d sent inherit notices, want 0 and 1", waiting, sent)
	}
}

// A second run finds nothing to end and changes nothing; a token written
// afterwards is not touched by the file.
func TestInheritSunsetIsIdempotent(t *testing.T) {
	pool := newDatabaseBefore0396(t)
	f := seedInheritTokens(t, pool)
	upgrade(t, pool)
	notices := applyInheritSunsetFile(t, pool)
	if !containsInheritSunsetNotice(notices, "0 inherit token(s) ended") {
		t.Errorf("the second run raised %q, want the notice that no token ended", notices)
	}
	assertUntouchedAfterTheUpgrade(t, pool, f)
}

// The CHECK constraint still admits `inherit`: a replica of the previous
// release can write it during a rolling upgrade without an error. The release
// reads such a row as holding nothing.
func TestInheritSunsetKeepsTheConstraintOpenForOldReplicasAndReadsTheirRowsAsNothing(t *testing.T) {
	pool := newDatabaseBefore0396(t)
	upgrade(t, pool)
	owner := newUser(t, pool, "inherit-late-write@example.test", "admin")
	id := createPreviousReleasePAT(t, pool, owner, "late")
	if _, err := pool.Exec(context.Background(),
		`UPDATE public.auth_core__token SET admin_access = 'inherit' WHERE id = $1`, id); err != nil {
		t.Fatalf("a replica of the previous release could not write inherit: %v", err)
	}

	// The resolver reads GUIDs: the same row on the converted catalog.
	converted := dbtest.New(t).Pool
	person := newConvertedUser(t, converted, "inherit-late-write@example.test", "admin")
	token := createPAT(t, converted, person, "late").ID
	mustExec(t, converted, `UPDATE public.auth_core__token SET admin_access = 'inherit' WHERE id = $1`, token)
	if got := resolveAdministration(t, converted, token, person); len(got) != 0 {
		t.Errorf("a row that says inherit resolves %v after the upgrade, want nothing (fail closed)", got)
	}
}

// On a database without public.auth_core__token the file changes nothing and
// says so, on both runs.
func TestInheritSunsetIsANoOpWithoutTheTokenTable(t *testing.T) {
	pool := newTokenAdminAccessDatabase(t)
	countRelations := func() int {
		var n int
		if err := pool.QueryRow(context.Background(), `
			SELECT count(*) FROM pg_class AS c
			JOIN pg_namespace AS n ON n.oid = c.relnamespace
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')`).Scan(&n); err != nil {
			t.Fatalf("count relations: %v", err)
		}
		return n
	}
	before := countRelations()
	for run := range 2 {
		notices := applyInheritSunsetFile(t, pool)
		if !containsInheritSunsetNotice(notices, "public.auth_core__token absent") {
			t.Errorf("run %d raised %q, want the notice that public.auth_core__token is absent", run+1, notices)
		}
	}
	if after := countRelations(); after != before {
		t.Errorf("0396 created %d relations on a database without auth_core__token", after-before)
	}
}

func containsInheritSunsetNotice(notices []string, fragment string) bool {
	for _, notice := range notices {
		if strings.Contains(notice, "0396") && strings.Contains(notice, fragment) {
			return true
		}
	}
	return false
}

// applyInheritSunsetFile runs 0396 on its own connection, in one transaction
// as the runner does, and returns the notices it raised.
func applyInheritSunsetFile(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	body, err := fs.ReadFile(platformmigrations.Files, "shared/"+inheritSunsetFile)
	if err != nil {
		t.Fatalf("read %s: %v", inheritSunsetFile, err)
	}
	var (
		mu      sync.Mutex
		notices []string
	)
	config := pool.Config().ConnConfig.Copy()
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, notice.Message)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, string(body))
		return err
	}); err != nil {
		t.Fatalf("apply %s: %v", inheritSunsetFile, err)
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), notices...)
}
