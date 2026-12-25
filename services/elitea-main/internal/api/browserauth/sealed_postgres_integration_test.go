package browserauth

// The sealed sign-in against the migrated tables (ADR-0059 R2.7b, issue
// 2600): a credential works once, two submissions at the same moment give
// one session, a person who is not active is refused and the credential stays
// unused, the elevation is at the credential's level, and the consume, the
// events and the notice rows commit together or not at all.
// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const sealedBootstrapSchemaPath = "../../infra/db/migrations/001_initial.sql"

type sealedDB struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	store    *PostgresSealedStore
	now      time.Time
}

func newSealedDB(t *testing.T) sealedDB {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal(err)
	}
	databaseName := fmt.Sprintf("elitea_sealed_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatal(err)
	}
	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the isolated database: %v", err)
		}
		adminPool.Close()
	})
	bootstrap, err := os.ReadFile(sealedBootstrapSchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(bootstrap)); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared migrations: %v", err)
	}
	if err := dbtest.InstallNaiveClockProbe(ctx, pool); err != nil {
		t.Fatal(err)
	}
	appender, err := securityaudit.NewPostgresAppender("elitea-main/sealed-signin-test")
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewPostgresSealedStore(pool, appender, adminaccess.WriteElevationNotices)
	if err != nil {
		t.Fatal(err)
	}
	db := sealedDB{pool: pool, appender: appender, store: store, now: time.Now().UTC().Truncate(time.Second)}
	// A standing administrator with an address: the activation notice's
	// recipient.
	db.person(t, "watcher@example.test", adminaccess.RoleAdmin)
	return db
}

// person creates an account, with an administration role when role is set.
func (db sealedDB) person(t *testing.T, email, role string) objectids.UserID {
	t.Helper()
	ctx := context.Background()
	var id objectids.UserID
	if err := db.pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`,
		email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if role != "" {
		if _, err := db.pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// issue issues a credential bound to userID and answers it with its candidate.
func (db sealedDB) issue(t *testing.T, userID objectids.UserID, level string) (adminaccess.IssuedSealedCredential, adminaccess.SealedCandidate) {
	t.Helper()
	ctx := context.Background()
	var issued adminaccess.IssuedSealedCredential
	if err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		issued, err = adminaccess.IssueSealedCredential(ctx, tx, db.appender, adminaccess.SealedIssue{
			UserID: userID, Level: level, At: db.now.Add(-time.Hour),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	candidate, err := db.store.LookupSealed(ctx, issued.Selector)
	if err != nil {
		t.Fatal(err)
	}
	return issued, candidate
}

func (db sealedDB) usedAt(t *testing.T, issued adminaccess.IssuedSealedCredential) *time.Time {
	t.Helper()
	var used *time.Time
	if err := db.pool.QueryRow(context.Background(),
		`SELECT used_at FROM elitea_auth.sealed_credentials WHERE id = $1`, issued.ID).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

func (db sealedDB) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSealedCredentialWorksOnceAndOnceOnlyUnderConcurrency(t *testing.T) {
	db := newSealedDB(t)
	ctx := context.Background()
	userID := db.person(t, "holder@example.test", "")

	_, first := db.issue(t, userID, adminaccess.ElevationLevelAdmin)
	if _, err := db.store.SignInSealed(ctx, SealedSignIn{Candidate: first, Reason: "drill", At: db.now}); err != nil {
		t.Fatalf("first use: %v", err)
	}
	_, err := db.store.SignInSealed(ctx, SealedSignIn{Candidate: first, Reason: "drill", At: db.now.Add(time.Minute)})
	if adminaccess.SealedRefusalOf(err) != adminaccess.SealedRefusalUsed {
		t.Fatalf("second use = %v, want the refusal used", err)
	}

	_, second := db.issue(t, userID, adminaccess.ElevationLevelAdmin)
	const submissions = 8
	var wg sync.WaitGroup
	results := make([]error, submissions)
	start := make(chan struct{})
	for index := range submissions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, results[index] = db.store.SignInSealed(ctx, SealedSignIn{Candidate: second, Reason: "race", At: db.now})
		}()
	}
	close(start)
	wg.Wait()
	succeeded := 0
	for _, err := range results {
		switch {
		case err == nil:
			succeeded++
		case adminaccess.SealedRefusalOf(err) == "" && !strings.Contains(err.Error(), "could not serialize"):
			t.Fatalf("a concurrent submission failed with %v, not a refusal", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("%d of %d concurrent submissions succeeded, want exactly one", succeeded, submissions)
	}
	if n := db.count(t, `SELECT count(*) FROM elitea_auth.admin_elevations WHERE user_id = $1`, userID); n != 2 {
		t.Fatalf("elevations = %d, want 2 (one per credential)", n)
	}
}

func TestSealedCredentialOfASuspendedPersonIsRefusedAndStaysUnused(t *testing.T) {
	db := newSealedDB(t)
	userID := db.person(t, "suspended@example.test", "")
	issued, candidate := db.issue(t, userID, adminaccess.ElevationLevelAdmin)
	if _, err := db.pool.Exec(context.Background(),
		`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	_, err := db.store.SignInSealed(context.Background(), SealedSignIn{Candidate: candidate, Reason: "x", At: db.now})
	if adminaccess.SealedRefusalOf(err) != adminaccess.SealedRefusalInactive {
		t.Fatalf("sign-in = %v, want the refusal inactive_user", err)
	}
	if used := db.usedAt(t, issued); used != nil {
		t.Fatalf("the credential was consumed at %s", used)
	}
}

func TestSealedAdminLevelCredentialDoesNotReachSuperAdmin(t *testing.T) {
	db := newSealedDB(t)
	ctx := context.Background()
	userID := db.person(t, "admin-level@example.test", "")
	_, candidate := db.issue(t, userID, adminaccess.ElevationLevelAdmin)
	signedIn, err := db.store.SignInSealed(ctx, SealedSignIn{Candidate: candidate, Reason: "outage", At: db.now})
	if err != nil {
		t.Fatal(err)
	}
	if signedIn.Elevation.Level != adminaccess.ElevationLevelAdmin || signedIn.Elevation.Path != adminaccess.ElevationPathSealed {
		t.Fatalf("elevation %+v, want admin on the sealed path", signedIn.Elevation)
	}
	settings := platformconfig.DefaultBreakGlassSettings()
	if got := signedIn.Elevation.ExpiresAt.Sub(signedIn.Elevation.StartedAt); got != settings.SealedDefault {
		t.Fatalf("duration %s, want the section's sealed default %s", got, settings.SealedDefault)
	}

	store, err := browsersession.NewPostgresStore(db.pool)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := browsersession.NewManager(store, browsersession.Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 8 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.ValidateSealed(ctx, signedIn.CookieValue)
	if err != nil {
		t.Fatalf("the sealed session does not validate: %v", err)
	}
	user := session.User()
	user.BrowserSessionProvider = browsersession.ProviderSealed
	resolver := legacyrbac.NewPostgresResolver(db.pool)
	gate := func(permission string) int {
		handler := apimw.RequireCentralPermissions(resolver, auth.PermissionModeAdministration, permission)(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		request := httptest.NewRequest(http.MethodGet, "/api/v2/admin/probe", nil)
		request = request.WithContext(auth.ContextWithAuthenticatedUser(request.Context(), user, auth.AuthenticationSourceSession))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if code := gate(adminaccess.SuperAdminPermission); code != http.StatusForbidden {
		t.Fatalf("a route that needs %s answered %d, want 403", adminaccess.SuperAdminPermission, code)
	}
	if code := gate(adminaccess.AdminAuthUsers); code != http.StatusOK {
		t.Fatalf("a route that needs %s answered %d, want 200 under the admin elevation", adminaccess.AdminAuthUsers, code)
	}
}

func TestSealedSignInWritesItsEventsAndNoticesTogether(t *testing.T) {
	db := newSealedDB(t)
	ctx := context.Background()
	userID := db.person(t, "events@example.test", "")
	issued, candidate := db.issue(t, userID, adminaccess.ElevationLevelAdmin)

	// The appender failing: nothing commits, the credential stays unused.
	failing, err := NewPostgresSealedStore(db.pool, securityaudit.FailingAppender{Err: errors.New("audit down")},
		adminaccess.WriteElevationNotices)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failing.SignInSealed(ctx, SealedSignIn{Candidate: candidate, Reason: "x", At: db.now}); err == nil {
		t.Fatal("a sign-in without its audit event succeeded")
	}
	if used := db.usedAt(t, issued); used != nil {
		t.Fatalf("the credential was consumed at %s without its event", used)
	}
	if n := db.count(t, `SELECT count(*) FROM elitea_auth.admin_elevations WHERE user_id = $1`, userID); n != 0 {
		t.Fatalf("elevations = %d after a failed append, want 0", n)
	}

	reason := "Identity provider outage; the reason text stays off the chain"
	signedIn, err := db.store.SignInSealed(ctx, SealedSignIn{Candidate: candidate, Reason: reason, At: db.now})
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.pool.QueryRow(ctx, `SELECT reason FROM elitea_auth.admin_elevations WHERE id = $1`,
		signedIn.Elevation.ID).Scan(&stored); err != nil || stored != reason {
		t.Fatalf("the elevation's reason = %q (%v), want the submitted one", stored, err)
	}
	rows, err := db.pool.Query(ctx, `
SELECT event -> 'data' -> 'elevation' ->> 'action', event::text FROM elitea_runtime.security_audit_outbox
WHERE event -> 'data' -> 'elevation' ->> 'credential_id' = $1 OR event -> 'data' -> 'elevation' ->> 'elevation_id' = $2
ORDER BY partition_seq`, issued.ID.String(), signedIn.Elevation.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]bool{}
	for rows.Next() {
		var action, raw string
		if err := rows.Scan(&action, &raw); err != nil {
			t.Fatal(err)
		}
		actions[action] = true
		if strings.Contains(raw, "reason text stays") {
			t.Fatalf("the %s event carries the reason text", action)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !actions["credential_used"] || !actions["started"] {
		t.Fatalf("events %v, want credential_used and started", actions)
	}
	if n := db.count(t, `SELECT count(*) FROM elitea_auth.admin_access_notices WHERE elevation_id = $1 AND kind = 'activation'`,
		signedIn.Elevation.ID); n == 0 {
		t.Fatal("no activation notice row was written with the sign-in")
	}
}

func TestSealedRefusalIsRecordedWithoutCallerText(t *testing.T) {
	db := newSealedDB(t)
	ctx := context.Background()
	if err := db.store.RecordRefusal(ctx, adminaccess.SealedSignInRefusal{
		Cause: adminaccess.SealedRefusalUnknown, ClientDigest: strings.Repeat("ab", 16), At: db.now,
	}); err != nil {
		t.Fatal(err)
	}
	if n := db.count(t, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event -> 'data' ->> 'action' = $1`,
		adminaccess.SealedSignInRefusedAction); n != 1 {
		var raw string
		_ = db.pool.QueryRow(ctx, `SELECT event::text FROM elitea_runtime.security_audit_outbox ORDER BY partition_seq DESC LIMIT 1`).Scan(&raw)
		t.Fatalf("refusal events = %d, want 1 (last event %s)", n, raw)
	}
}
