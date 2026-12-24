package notify_test

// The notification route tables and the default route of shared 0338
// (ADR-0058 E5.6a, issue 2408) against a database built from the whole
// migration history: the migration creates three tables and exactly one
// default route, and a rerun adds none; the default route's recipients are
// the holders of security.signals.view (with no Security auditor, a
// super_admin and an admin; never a suspended holder); deleting a user
// removes the id from every route's named recipients. Skipped without
// ELITEA_TEST_DATABASE_URL, like every other *_postgres_integration_test.go.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io/fs"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const routesMigration = "shared/0338_security_signal_notification_routes.sql"

// newCorpusPool is an isolated database with the bootstrap schema and every
// shared migration applied.
func newCorpusPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	databaseName := fmt.Sprintf("elitea_notify_routes_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated integration database: %v", err)
	}
	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quoted+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("open isolated integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated integration database: %v", err)
		}
		adminPool.Close()
	})
	if err := db.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply shared migrations: %v", err)
	}
	return pool
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestMigrationCreatesTheTablesAndOneDefaultRoute(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	for _, table := range []string{
		"elitea_runtime.security_signal_notification_routes",
		"elitea_runtime.security_signal_notification_deliveries",
		"elitea_runtime.security_signal_notification_counters",
	} {
		if count(t, pool, `SELECT count(*) FROM pg_class WHERE oid = to_regclass($1)`, table) != 1 {
			t.Fatalf("%s was not created", table)
		}
	}

	check := func(when string) {
		t.Helper()
		if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_routes`); n != 1 {
			t.Fatalf("%s: %d routes, want exactly the default one", when, n)
		}
		route, err := notify.NewStore(pool).DefaultRoute(ctx)
		if err != nil {
			t.Fatalf("%s: default route: %v", when, err)
		}
		want := notify.Route{
			ID: route.ID, Name: "Default security route", Enabled: true,
			MinSeverity: securitysignal.SeverityHigh, MinConfidence: securitysignal.ConfidenceMedium,
			Categories: []string{}, ProjectIDs: []objectids.ProjectID{}, IncludeFloorTypes: true, IncludeDerived: true,
			Recipients: notify.Recipients{
				Kind: notify.RecipientPermission, Permission: "security.signals.view",
				Roles: []string{}, UserIDs: []int64{},
			},
			Channels:       []notify.Channel{notify.ChannelBell, notify.ChannelEmail},
			RateCapPerHour: 20, DigestHourUTC: route.DigestHourUTC, IsDefault: true,
			CreatedAt: route.CreatedAt, UpdatedAt: route.UpdatedAt,
		}
		if route.DigestHourUTC == nil || *route.DigestHourUTC != notify.DefaultDigestHourUTC {
			t.Fatalf("%s: default route digest hour %v, want %d", when, route.DigestHourUTC, notify.DefaultDigestHourUTC)
		}
		if fmt.Sprintf("%+v", route) != fmt.Sprintf("%+v", want) {
			t.Fatalf("%s: default route\n got %+v\nwant %+v", when, route, want)
		}
	}
	check("after the migration")

	body, err := fs.ReadFile(migrations.Files, routesMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("rerun %s: %v", routesMigration, err)
	}
	check("after a rerun")

	// A second default route is impossible, whoever writes it.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_notification_routes
    (name, min_severity, min_confidence, recipient_kind, recipient_permission, channels, is_default)
VALUES ('second', 'low', 'low', 'permission', 'security.signals.view', '{bell}', true)`); err == nil {
		t.Fatal("a second default route was written")
	}
	if _, err := notify.NewStore(pool).CreateRoute(ctx, notify.Route{IsDefault: true}); !errors.Is(err, notify.ErrDefaultRoute) {
		t.Fatalf("CreateRoute of a default route = %v, want ErrDefaultRoute", err)
	}
}

// The default route stays the floor types' route: an update that disables
// it or drops the floor types or the derived signals is refused, and an
// update that keeps them goes through.
func TestUpdateRouteKeepsTheDefaultRouteDelivering(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)
	def, err := store.DefaultRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*notify.Route){
		"disabled":         func(r *notify.Route) { r.Enabled = false },
		"no floor types":   func(r *notify.Route) { r.IncludeFloorTypes = false },
		"no derived types": func(r *notify.Route) { r.IncludeDerived = false },
	} {
		r := def
		change(&r)
		if _, err := store.UpdateRoute(ctx, r); !errors.Is(err, notify.ErrDefaultRoute) {
			t.Errorf("%s: UpdateRoute = %v, want ErrDefaultRoute", name, err)
		}
	}
	stored, err := store.DefaultRoute(ctx)
	if err != nil || !stored.Enabled || !stored.IncludeFloorTypes || !stored.IncludeDerived {
		t.Fatalf("the default route after refused updates = %+v (err %v)", stored, err)
	}
	r := def
	r.RateCapPerHour = 40
	if updated, err := store.UpdateRoute(ctx, r); err != nil || updated.RateCapPerHour != 40 || !updated.IsDefault {
		t.Fatalf("UpdateRoute of the cap = %+v (err %v)", updated, err)
	}
	missing := def
	missing.ID, missing.Enabled = 999999, false
	if _, err := store.UpdateRoute(ctx, missing); !errors.Is(err, notify.ErrRouteNotFound) {
		t.Fatalf("UpdateRoute of a missing route = %v, want ErrRouteNotFound", err)
	}
}

// mobile_push is reserved for ADR-0046 delivery: the store refuses a route
// that names it, on create and on update, and the seeded default route does
// not name it.
func TestRouteStoreRefusesTheReservedMobilePushChannel(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)

	def, err := store.DefaultRoute(ctx)
	if err != nil {
		t.Fatalf("DefaultRoute: %v", err)
	}
	if slices.Contains(def.Channels, notify.ChannelMobilePush) {
		t.Fatalf("the default route names mobile_push: %v", def.Channels)
	}

	route := notify.Route{
		Name:           "push to the on-call phone",
		Enabled:        true,
		MinSeverity:    "high",
		MinConfidence:  "medium",
		Recipients:     notify.Recipients{Kind: notify.RecipientPermission, Permission: "security.signals.view"},
		Channels:       []notify.Channel{notify.ChannelBell, notify.ChannelMobilePush},
		RateCapPerHour: 5,
	}
	if _, err := store.CreateRoute(ctx, route); !errors.Is(err, notify.ErrInvalidRoute) {
		t.Fatalf("CreateRoute with mobile_push = %v, want ErrInvalidRoute", err)
	}
	route.Channels = []notify.Channel{notify.ChannelBell}
	created, err := store.CreateRoute(ctx, route)
	if err != nil {
		t.Fatalf("CreateRoute: %v", err)
	}
	created.Channels = []notify.Channel{notify.ChannelMobilePush}
	if _, err := store.UpdateRoute(ctx, created); !errors.Is(err, notify.ErrInvalidRoute) {
		t.Fatalf("UpdateRoute to mobile_push = %v, want ErrInvalidRoute", err)
	}
	got, err := store.GetRoute(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetRoute: %v", err)
	}
	if !slices.Equal(got.Channels, []notify.Channel{notify.ChannelBell}) {
		t.Fatalf("channels after the refused update = %v, want [bell]", got.Channels)
	}
}

func createUser(t *testing.T, pool *pgxpool.Pool, email string, suspended bool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name, suspended) VALUES ($1, $1, $2) RETURNING id`,
		email, suspended).Scan(&id); err != nil {
		t.Fatalf("create %s: %v", email, err)
	}
	return id
}

func assignRole(t *testing.T, pool *pgxpool.Pool, user int64, role, mode string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = $3
ON CONFLICT (user_id, role_id) DO NOTHING`, user, role, mode)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("assign %s/%s to %d: %v (rows %d)", role, mode, user, err, tag.RowsAffected())
	}
}

// grantProjectView gives user a project role holding
// security.signals.project.view in project (created when missing), the
// grant the recipient scope (scope.go) asks the resolver about.
func grantProjectView(t *testing.T, pool *pgxpool.Pool, user, project int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.project (id, name, owner_id) VALUES ($1::bigint, 'signal-scope-' || $1::bigint::text, $2::bigint)
ON CONFLICT (id) DO NOTHING`, project, user); err != nil {
		t.Fatalf("create project %d: %v", project, err)
	}
	var role int64
	if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1::bigint, 'signal_viewer_' || $2::bigint::text) RETURNING id`,
		project, user).Scan(&role); err != nil {
		t.Fatalf("create the viewer role of %d in %d: %v", user, project, err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, $3)`,
		project, role, adminaccess.SecuritySignalsProjectView); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, $3)`,
		project, user, role); err != nil {
		t.Fatal(err)
	}
}

// projectViews is the production recipient scope over the test database.
func projectViews(pool *pgxpool.Pool) notify.ProjectViews {
	return notify.ResolverProjectViews{Resolver: legacyrbac.NewPostgresResolver(pool)}
}

// administrationHolders are the users who hold any administration-mode role,
// before the test adds its own: the bootstrap account holds `admin`.
func administrationHolders(t *testing.T, pool *pgxpool.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT DISTINCT ur.user_id::bigint FROM public.auth_core__user_role ur
JOIN public.auth_core__role r ON r.id = ur.role_id
JOIN public.auth_core__user u ON u.id = ur.user_id
WHERE r.mode = 'administration' AND r.name IN ('super_admin', 'admin') AND NOT u.suspended`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func sorted(ids ...[]int64) []int64 {
	var out []int64
	for _, list := range ids {
		out = append(out, list...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestDefaultRouteReachesTheHoldersOfTheViewPermission(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)
	if count(t, pool, `
SELECT count(*) FROM public.auth_core__user_role ur
JOIN public.auth_core__role r ON r.id = ur.role_id
WHERE r.mode = 'administration' AND r.name = 'security_auditor'`) != 0 {
		t.Fatal("the fixture already has a Security auditor")
	}
	existing := administrationHolders(t, pool)

	superAdmin := createUser(t, pool, "route-super@autotest.local", false)
	assignRole(t, pool, superAdmin, "super_admin", "administration")
	admin := createUser(t, pool, "route-admin@autotest.local", false)
	assignRole(t, pool, admin, "admin", "administration")
	suspended := createUser(t, pool, "route-suspended@autotest.local", true)
	assignRole(t, pool, suspended, "admin", "administration")
	// A project administrator through the default-mode `admin` role holds
	// security.signals.project.view only: never a recipient of the default
	// route.
	projectAdmin := createUser(t, pool, "route-project-admin@autotest.local", false)
	assignRole(t, pool, projectAdmin, "admin", "default")

	route, err := store.DefaultRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Recipients(ctx, route.Recipients)
	if err != nil {
		t.Fatal(err)
	}
	if want := sorted(existing, []int64{superAdmin, admin}); !slices.Equal(got, want) {
		t.Fatalf("with no Security auditor the default route reaches %v, want the super_admin and admin holders %v", got, want)
	}
	if slices.Contains(got, suspended) || slices.Contains(got, projectAdmin) {
		t.Fatalf("a suspended holder or a project administrator is a recipient: %v", got)
	}

	auditor := createUser(t, pool, "route-auditor@autotest.local", false)
	assignRole(t, pool, auditor, "security_auditor", "administration")
	got, err = store.Recipients(ctx, route.Recipients)
	if err != nil {
		t.Fatal(err)
	}
	if want := sorted(existing, []int64{superAdmin, admin, auditor}); !slices.Equal(got, want) {
		t.Fatalf("with a Security auditor the default route reaches %v, want %v", got, want)
	}

	// Resolve: a high signal of medium confidence reaches them through the
	// default route; one of low confidence matches no route.
	resolved, err := store.Resolve(ctx, notify.SignalView{
		Type: "prompt.injection", Category: "prompt", Severity: "high", Confidence: "medium", ProjectID: objectids.ProjectIDFromTestNumber(3),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || !resolved[0].Route.IsDefault || !slices.Equal(resolved[0].UserIDs, got) {
		t.Fatalf("Resolve = %+v", resolved)
	}
	resolved, err = store.Resolve(ctx, notify.SignalView{
		Type: "prompt.injection", Category: "prompt", Severity: "high", Confidence: "low", ProjectID: objectids.ProjectIDFromTestNumber(3),
	})
	if err != nil || len(resolved) != 0 {
		t.Fatalf("a high signal of low confidence resolved %+v (err %v)", resolved, err)
	}

	// A holder only through a role the built-in record marks unassignable
	// (the legacy administration `system` role) is a platform principal,
	// never a recipient, by permission or by role name.
	if _, err := pool.Exec(ctx, `
WITH system_role AS (
    INSERT INTO public.auth_core__role (name, mode) VALUES ('system', 'administration') RETURNING id
), granted AS (
    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT id, 'security.signals.view' FROM system_role
)
INSERT INTO elitea_auth.admin_role_seeds (role_id, name, mode, marker, seeded_by)
SELECT id, 'system', 'administration', 'unassignable', 'notify-test' FROM system_role`); err != nil {
		t.Fatalf("seed the legacy system role: %v", err)
	}
	principal := createUser(t, pool, "route-system-principal@autotest.local", false)
	assignRole(t, pool, principal, "system", "administration")
	if again, err := store.Recipients(ctx, route.Recipients); err != nil || slices.Contains(again, principal) {
		t.Fatalf("the default route reaches the system principal: %v (err %v)", again, err)
	}
	if bySystem, err := store.Recipients(ctx, notify.Recipients{Kind: notify.RecipientRoles, Roles: []string{"system"}}); err != nil || len(bySystem) != 0 {
		t.Fatalf("named role system resolved %v (err %v), want nobody", bySystem, err)
	}

	// Named roles and named users resolve the same way, suspended excluded.
	byRole, err := store.Recipients(ctx, notify.Recipients{Kind: notify.RecipientRoles, Roles: []string{"super_admin"}})
	if err != nil || !slices.Contains(byRole, superAdmin) || slices.Contains(byRole, admin) {
		t.Fatalf("named role super_admin resolved %v (err %v)", byRole, err)
	}
	byUser, err := store.Recipients(ctx, notify.Recipients{Kind: notify.RecipientUsers, UserIDs: []int64{admin, suspended, 999999}})
	if err != nil || !slices.Equal(byUser, []int64{admin}) {
		t.Fatalf("named users resolved %v (err %v), want only the active, existing one", byUser, err)
	}
}

func TestRouteCRUDRoundTrips(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)
	created, err := store.CreateRoute(ctx, notify.Route{
		Name: "Prompt attacks, project 7", Enabled: true,
		MinSeverity: securitysignal.SeverityMedium, MinConfidence: securitysignal.ConfidenceHigh,
		Categories: []string{"prompt"}, ProjectIDs: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(7)},
		Recipients:     notify.Recipients{Kind: notify.RecipientRoles, Roles: []string{"security_auditor"}},
		Channels:       []notify.Channel{notify.ChannelWebPush},
		RateCapPerHour: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.GetRoute(ctx, created.ID)
	if err != nil || got.Name != created.Name || !slices.Equal(got.ProjectIDs, []objectids.ProjectID{objectids.ProjectIDFromTestNumber(7)}) || got.IsDefault {
		t.Fatalf("GetRoute = %+v (err %v)", got, err)
	}
	got.RateCapPerHour, got.Enabled = 9, false
	updated, err := store.UpdateRoute(ctx, got)
	if err != nil || updated.RateCapPerHour != 9 || updated.Enabled {
		t.Fatalf("UpdateRoute = %+v (err %v)", updated, err)
	}
	routes, err := store.ListRoutes(ctx)
	if err != nil || len(routes) != 2 || !routes[0].IsDefault {
		t.Fatalf("ListRoutes = %+v (err %v), want the default first", routes, err)
	}
	def := routes[0]
	if err := store.DeleteRoute(ctx, def.ID); !errors.Is(err, notify.ErrDefaultRoute) {
		t.Fatalf("deleting the default route = %v, want ErrDefaultRoute", err)
	}
	if err := store.DeleteRoute(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetRoute(ctx, created.ID); !errors.Is(err, notify.ErrRouteNotFound) {
		t.Fatalf("GetRoute after delete = %v", err)
	}
}

// Deleting a user removes the id from every route's named recipients, with
// the person's deliveries and counters; another person's rows stay.
func TestRemoveUsersLeavesNoRouteNamingThePerson(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	store := notify.NewStore(pool)
	gone := createUser(t, pool, "route-gone@autotest.local", false)
	kept := createUser(t, pool, "route-kept@autotest.local", false)
	var routeIDs []int64
	for i, users := range [][]int64{{gone, kept}, {kept, gone}, {gone}} {
		r, err := store.CreateRoute(ctx, notify.Route{
			Name: fmt.Sprintf("named %d", i), Enabled: true,
			MinSeverity: securitysignal.SeverityHigh, MinConfidence: securitysignal.ConfidenceMedium,
			Recipients:     notify.Recipients{Kind: notify.RecipientUsers, UserIDs: users},
			Channels:       []notify.Channel{notify.ChannelBell},
			RateCapPerHour: 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		routeIDs = append(routeIDs, r.ID)
	}
	signal := uuid.New()
	for _, user := range []int64{gone, kept} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_notification_deliveries (route_id, signal_event_id, recipient_user_id, channel, state)
VALUES ($1, $2, $3, 'bell', 'sent')`, routeIDs[0], signal, user); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_notification_counters (route_id, recipient_user_id, hour_start, class, sent)
VALUES ($1, $2, date_trunc('hour', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', 'standard', 1)`, routeIDs[0], user); err != nil {
			t.Fatal(err)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := (notify.RecipientEraser{}).EraseRouteRecipients(ctx, tx, []int64{gone}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if n := count(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_notification_routes WHERE $1 = ANY(recipient_user_ids)`, gone); n != 0 {
		t.Fatalf("%d route(s) still name the deleted user", n)
	}
	want := map[int64][]int64{routeIDs[0]: {kept}, routeIDs[1]: {kept}, routeIDs[2]: {}}
	for id, users := range want {
		r, err := store.GetRoute(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(r.Recipients.UserIDs, users) {
			t.Fatalf("route %d names %v, want %v", id, r.Recipients.UserIDs, users)
		}
	}
	for _, table := range []string{"deliveries", "counters"} {
		query := `SELECT count(*) FROM elitea_runtime.security_signal_notification_` + table + ` WHERE recipient_user_id = $1`
		if n := count(t, pool, query, gone); n != 0 {
			t.Fatalf("%d %s row(s) of the deleted user remain", n, table)
		}
		if n := count(t, pool, query, kept); n != 1 {
			t.Fatalf("the other person's %s row is gone (%d)", table, n)
		}
	}
}
