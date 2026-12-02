package admin_test

// The report of broad legacy permissions and the early replacement (ADR-0059
// R4.5, issue 2551), against a database, with the REAL legacyrbac resolver.
// Every refusal is followed by a SQL read that proves the role did not move.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

// The fixture role: a custom role that holds runtime.plugins and one of the
// names that replace it.
const legacyFixtureRole = "plugin_operator"

// legacyOperator holds the matrix permissions, the legacy name and every
// proposed name but platform.email.manage.
const legacyOperator = "legacy-operator@autotest.local"

func legacyRouter(env escalationEnvironment, email string) chi.Router {
	id := fmt.Sprint(env.ids[email])
	principal := auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}
	handler := admin.NewHandler(env.pool, admin.WithPermissionResolver(legacyrbac.NewPostgresResolver(env.pool)))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), principal)))
		})
	})
	router.Get("/admin"+admin.LegacyPermissionsPath, handler.AccessLegacyPermissions)
	router.Post("/admin"+admin.LegacyPermissionReplacePath, handler.AccessLegacyPermissionReplace)
	return router
}

func newLegacyEnvironment(t *testing.T) escalationEnvironment {
	t.Helper()
	env := newEscalationEnvironment(t)
	ctx := context.Background()
	operatorSet := []string{adminaccess.ConfigurationRolesPermissionsEdit, adminaccess.ConfigurationRolesPermissionsView,
		adminaccess.RuntimePlugins}
	for _, name := range adminaccess.LegacyReplacement(adminaccess.RuntimePlugins) {
		if name != adminaccess.PlatformEmailManage {
			operatorSet = append(operatorSet, name)
		}
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO public.auth_core__role (name, mode) VALUES ($1, 'administration'), ('legacy_operator', 'administration')`,
			[]any{legacyFixtureRole}},
		{`INSERT INTO public.auth_core__role_permission (role_id, permission)
			SELECT id, unnest($2::text[]) FROM public.auth_core__role WHERE mode = 'administration' AND name = $1`,
			[]any{legacyFixtureRole, []string{adminaccess.RuntimePlugins, adminaccess.PlatformConfigView}}},
		{`INSERT INTO public.auth_core__role_permission (role_id, permission)
			SELECT id, unnest($1::text[]) FROM public.auth_core__role WHERE mode = 'administration' AND name = 'legacy_operator'`,
			[]any{operatorSet}},
		{`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Legacy operator')`, []any{legacyOperator}},
		{`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT account.id, role.id FROM public.auth_core__user account, public.auth_core__role role
			WHERE account.email = $1 AND role.mode = 'administration' AND role.name = 'legacy_operator'`,
			[]any{legacyOperator}},
	} {
		if _, err := env.pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed %q: %v", statement.sql, err)
		}
	}
	env.ids[legacyOperator] = userID(t, env.pool, legacyOperator)
	return env
}

func legacyPosture(t *testing.T, env escalationEnvironment) adminaccess.PostureResult {
	t.Helper()
	var checks []adminaccess.PostureCheck
	for _, check := range adminaccess.PostureChecks() {
		if check.ID == adminaccess.PostureCustomRoleLegacyPermission {
			checks = append(checks, check)
		}
	}
	results, err := adminaccess.RunPosture(context.Background(), adminaccess.PostureSources{DB: env.pool}, checks)
	if err != nil || len(results) != 1 {
		t.Fatalf("run the posture check: %v (%d results)", err, len(results))
	}
	return results[0]
}

type legacyReport struct {
	Roles []struct {
		Name     string   `json:"name"`
		Legacy   []string `json:"legacy"`
		Proposed []string `json:"proposed"`
		Add      []string `json:"add"`
	} `json:"roles"`
}

func readLegacyReport(t *testing.T, router chi.Router) legacyReport {
	t.Helper()
	recorder := adminDo(t, router, http.MethodGet, "/admin/access/legacy_permissions", nil)
	expectStatus(t, recorder, http.StatusOK)
	var report legacyReport
	if err := json.Unmarshal(recorder.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	return report
}

func TestLegacyReplacementRemovesTheBroadNameAndAddsExactlyTheProposedSet(t *testing.T) {
	env := newLegacyEnvironment(t)
	router := legacyRouter(env, escalationSuper)
	proposed := adminaccess.LegacyReplacement(adminaccess.RuntimePlugins)

	// The report lists the fixture role with the proposed set; the posture
	// list warns about it.
	report := readLegacyReport(t, router)
	if len(report.Roles) != 2 || report.Roles[0].Name != "legacy_operator" || report.Roles[1].Name != legacyFixtureRole {
		t.Fatalf("report roles = %+v", report.Roles)
	}
	fixture := report.Roles[1]
	if !slices.Equal(fixture.Legacy, []string{adminaccess.RuntimePlugins}) || !slices.Equal(fixture.Proposed, proposed) ||
		slices.Contains(fixture.Add, adminaccess.PlatformConfigView) || len(fixture.Add) != len(proposed)-1 {
		t.Fatalf("fixture report = %+v", fixture)
	}
	before := legacyPosture(t, env)
	if before.Pass || !slices.Contains(before.Facts.Roles, legacyFixtureRole) {
		t.Fatalf("posture before = %+v, want a warn naming %s", before, legacyFixtureRole)
	}

	recorder := adminDo(t, router, http.MethodPost, "/admin/access/legacy_permissions/"+legacyFixtureRole+"/replace", nil)
	expectStatus(t, recorder, http.StatusOK)

	// Exactly the proposed set: the legacy name gone, the held name kept,
	// nothing else.
	if got := grantsSQL(t, env.pool, "administration", legacyFixtureRole); !slices.Equal(got, proposed) {
		t.Fatalf("role set after = %v, want exactly %v", got, proposed)
	}
	// The change is on the security audit chain, with the sets before and
	// after.
	events := accessEvents(t, env.pool)
	if len(events) != 1 || events[0].Subject != "role/administration:"+legacyFixtureRole ||
		!slices.Equal(events[0].Access.After, proposed) ||
		!slices.Contains(events[0].Access.Before, adminaccess.RuntimePlugins) {
		t.Fatalf("admin.access.changed events = %+v, want one with the sets before and after", events)
	}
	after := legacyPosture(t, env)
	if slices.Contains(after.Facts.Roles, legacyFixtureRole) {
		t.Fatalf("posture after still names %s: %+v", legacyFixtureRole, after)
	}

	// A second run has nothing to replace.
	expectStatus(t, adminDo(t, router, http.MethodPost,
		"/admin/access/legacy_permissions/"+legacyFixtureRole+"/replace", nil), http.StatusConflict)
}

func TestLegacyReplacementRefusesACallerWhoLacksAProposedPermission(t *testing.T) {
	env := newLegacyEnvironment(t)
	router := legacyRouter(env, legacyOperator)
	before := grantsSQL(t, env.pool, "administration", legacyFixtureRole)

	recorder := adminDo(t, router, http.MethodPost, "/admin/access/legacy_permissions/"+legacyFixtureRole+"/replace", nil)
	expectRefusal(t, recorder, adminaccess.CodePermissionNotHeld)
	var body struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !slices.Equal(body.Permissions, []string{adminaccess.PlatformEmailManage}) {
		t.Fatalf("missing = %v, want only %s", body.Permissions, adminaccess.PlatformEmailManage)
	}
	if got := grantsSQL(t, env.pool, "administration", legacyFixtureRole); !slices.Equal(got, before) {
		t.Fatalf("role moved after the refusal: %v, was %v", got, before)
	}

	// The caller's own role is locked to the caller.
	expectRefusal(t, adminDo(t, router, http.MethodPost, "/admin/access/legacy_permissions/legacy_operator/replace", nil),
		adminaccess.CodeOwnRoleLocked)
}

func TestLegacyReplacementLeavesABuiltInRoleAlone(t *testing.T) {
	env := newLegacyEnvironment(t)
	seedBuiltIn(t, env.pool, legacyFixtureRole)
	router := legacyRouter(env, escalationSuper)

	for _, role := range readLegacyReport(t, router).Roles {
		if role.Name == legacyFixtureRole {
			t.Fatalf("a built-in role is in the report: %+v", role)
		}
	}
	before := grantsSQL(t, env.pool, "administration", legacyFixtureRole)
	expectRefusal(t, adminDo(t, router, http.MethodPost, "/admin/access/legacy_permissions/"+legacyFixtureRole+"/replace", nil),
		adminaccess.CodeSetLocked)
	if got := grantsSQL(t, env.pool, "administration", legacyFixtureRole); !slices.Equal(got, before) {
		t.Fatalf("built-in role moved: %v, was %v", got, before)
	}
	expectStatus(t, adminDo(t, router, http.MethodPost, "/admin/access/legacy_permissions/nobody/replace", nil),
		http.StatusNotFound)
}
