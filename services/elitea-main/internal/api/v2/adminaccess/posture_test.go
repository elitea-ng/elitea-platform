package adminaccess_test

// The access posture route (ADR-0059 R2.14a, issue 2528) behind its gate,
// with fake checks. The checks themselves, on PostgreSQL, are
// posture_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// postureResponse is the wire shape the tests read.
type postureResponse struct {
	Checks []struct {
		ID       string `json:"id"`
		Severity string `json:"severity"`
		State    string `json:"state"`
		TextKey  string `json:"text_key"`
		Text     string `json:"text"`
		Facts    struct {
			Count  int      `json:"count"`
			Roles  []string `json:"roles"`
			People []struct {
				ID    objectids.UserID `json:"id"`
				Name  string           `json:"name"`
				Email string           `json:"email"`
			} `json:"people"`
			Credentials []struct {
				ID        string    `json:"id"`
				Label     string    `json:"label"`
				Level     string    `json:"level"`
				Unbound   bool      `json:"unbound"`
				IssuedAt  time.Time `json:"issued_at"`
				ExpiresAt time.Time `json:"expires_at"`
			} `json:"credentials"`
			Elevations []string `json:"elevations"`
		} `json:"facts"`
	} `json:"checks"`
	Failures  int       `json:"failures"`
	Warnings  int       `json:"warnings"`
	Notices   int       `json:"notices"`
	CheckedAt time.Time `json:"checked_at"`
}

func (p postureResponse) check(t *testing.T, id string) (severity, state, text string, count int, roles []string) {
	t.Helper()
	for _, c := range p.Checks {
		if c.ID == id {
			return c.Severity, c.State, c.Text, c.Facts.Count, c.Facts.Roles
		}
	}
	t.Fatalf("the list has no check %s", id)
	return "", "", "", 0, nil
}

// servePosture drives GET /access/posture behind the gate the production
// router puts in front of it.
func servePosture(t *testing.T, handler *console.PostureHandler, resolver auth.PermissionResolver, user auth.User) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	handler.Register(r, apimw.RequireCentralPermissions(resolver, auth.PermissionModeAdministration,
		registry.AccessRolesView, registry.AdminAuthUsers, registry.ModesUsers))
	req := httptest.NewRequest(http.MethodGet, console.PosturePath, nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), user))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func decodePosture(t *testing.T, rec *httptest.ResponseRecorder) postureResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("posture: %d %s", rec.Code, rec.Body)
	}
	var body postureResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// postureDirectory: user 1 is a security auditor (access.roles.view), user 2
// an LLM manager (no Access permission).
func postureDirectory() *directory {
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(1)] = []string{registry.RoleSecurityAuditor}
	d.users[objectids.UserIDFromTestNumber(2)] = []string{registry.RoleLLMManager}
	return d
}

func fixedCheck(id string, severity registry.PostureSeverity, pass bool) registry.PostureCheck {
	return registry.PostureCheck{ID: id, Severity: severity,
		Run: func(context.Context, registry.PostureSources) (registry.PostureFinding, error) {
			return registry.PostureFinding{Pass: pass, Text: id, Facts: registry.PostureFacts{Count: 3}}, nil
		}}
}

// A holder of access.roles.view reads the list; only a fail that does not
// pass is counted as a failure, and an info finding (the super_admin count)
// is a notice. A caller without the permission gets 403 and runs nothing.
func TestThePostureRouteCountsOnlyFailsAsFailures(t *testing.T) {
	t.Parallel()
	ran := 0
	counting := func(check registry.PostureCheck) registry.PostureCheck {
		run := check.Run
		check.Run = func(ctx context.Context, s registry.PostureSources) (registry.PostureFinding, error) {
			ran++
			return run(ctx, s)
		}
		return check
	}
	handler := console.NewPostureHandler(registry.PostureSources{DB: unusedQuerier{}}).WithChecks([]registry.PostureCheck{
		counting(fixedCheck("broken_role", registry.PostureFail, false)),
		counting(fixedCheck("fine_role", registry.PostureFail, true)),
		counting(fixedCheck("tokens", registry.PostureWarn, false)),
		counting(fixedCheck(registry.PostureSuperAdminHolders, registry.PostureInfo, false)),
	})
	d := postureDirectory()
	body := decodePosture(t, servePosture(t, handler, d, auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()}))
	if body.Failures != 1 || body.Warnings != 1 || body.Notices != 1 || len(body.Checks) != 4 {
		t.Fatalf("failures %d, warnings %d, notices %d, %d checks; want 1, 1, 1, 4",
			body.Failures, body.Warnings, body.Notices, len(body.Checks))
	}
	severity, state, _, count, roles := body.check(t, registry.PostureSuperAdminHolders)
	if severity != "info" || state != registry.PostureStateAttention || count != 3 || roles == nil {
		t.Fatalf("the super_admin count: %s %s %d %v", severity, state, count, roles)
	}
	if _, state, _, _, _ := body.check(t, "fine_role"); state != registry.PostureStatePass {
		t.Fatalf("a passing check: %s", state)
	}
	for _, c := range body.Checks {
		if c.TextKey != "admin.access.posture."+c.ID {
			t.Errorf("%s: text key %q", c.ID, c.TextKey)
		}
	}

	ran = 0
	if rec := servePosture(t, handler, d, auth.User{ID: objectids.UserIDFromTestNumber(2).String(), UserID: objectids.UserIDFromTestNumber(2).String()}); rec.Code != http.StatusForbidden {
		t.Fatalf("a caller without access.roles.view: %d, want 403", rec.Code)
	}
	if ran != 0 {
		t.Fatal("a refused caller ran the checks")
	}
}

func TestThePostureRouteFailsClosed(t *testing.T) {
	t.Parallel()
	d := postureDirectory()
	holder := auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()}
	if rec := servePosture(t, console.NewPostureHandler(registry.PostureSources{}), d, holder); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no database: %d, want 503", rec.Code)
	}
	broken := console.NewPostureHandler(registry.PostureSources{DB: unusedQuerier{}}).WithChecks([]registry.PostureCheck{{
		ID: "broken", Severity: registry.PostureInfo,
		Run: func(context.Context, registry.PostureSources) (registry.PostureFinding, error) {
			return registry.PostureFinding{}, errors.New("unreadable")
		},
	}})
	if rec := servePosture(t, broken, d, holder); rec.Code != http.StatusInternalServerError {
		t.Fatalf("an unreadable check: %d, want 500", rec.Code)
	}
}

// unusedQuerier stands for the database of a handler whose checks are fakes.
type unusedQuerier struct{}

func (unusedQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unusedQuerier: no database")
}

func (unusedQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// formAdminWorld is the database the check of R2.15 reads: the key, an
// enabled identity provider row and the usable sealed credentials.
type formAdminWorld struct {
	refuse   bool
	provider bool
	sealed   int
}

type formAdminRow struct{ value any }

func (r formAdminRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("formAdminRow: one column")
	}
	switch target := dest[0].(type) {
	case *bool:
		*target = r.value.(bool)
	case *int:
		*target = r.value.(int)
	default:
		return errors.New("formAdminRow: unexpected scan target")
	}
	return nil
}

func (w formAdminWorld) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("formAdminWorld: no list query")
}

func (w formAdminWorld) QueryRow(_ context.Context, statement string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(statement, "to_regclass"):
		return formAdminRow{true}
	case strings.Contains(statement, "centry.platform_config"):
		return formAdminRow{w.refuse}
	case strings.Contains(statement, "elitea_auth.identity_providers"):
		return formAdminRow{w.provider}
	case strings.Contains(statement, "elitea_auth.sealed_credentials"):
		// Only super_admin credentials of an active account count.
		if !strings.Contains(statement, "credential.level = $2") || !strings.Contains(statement, "account.suspended = false") {
			return formAdminRow{-1}
		}
		return formAdminRow{w.sealed}
	}
	return formAdminRow{nil}
}

// The check of R2.15 (form_admin_beside_single_sign_on, `warn`): it warns
// while break_glass.refuse_form_admin is off, single sign-on serves (the
// plane mounted at boot and a provider configured: the refusal's own
// predicate) and a super_admin sealed credential can be used, and passes
// with the key on. Form sign-in off, no provider, a provider enabled after a
// Form-only boot, or no sealed credential pass too.
func TestThePostureWarnsOfFormAdministrationBesideSingleSignOn(t *testing.T) {
	previous := registry.CurrentSignInPlanes()
	t.Cleanup(func() { registry.SetSignInPlanes(previous) })
	check := func(planes registry.SignInPlanes, world formAdminWorld) (string, string, string, int, int) {
		t.Helper()
		registry.SetSignInPlanes(planes)
		var only []registry.PostureCheck
		for _, c := range registry.PostureChecks() {
			if c.ID == registry.PostureFormAdminBesideSingleSignOn {
				only = append(only, c)
			}
		}
		handler := console.NewPostureHandler(registry.PostureSources{DB: world}).WithChecks(only)
		body := decodePosture(t, servePosture(t, handler, postureDirectory(), auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()}))
		severity, state, text, count, _ := body.check(t, registry.PostureFormAdminBesideSingleSignOn)
		return severity, state, text, count, body.Warnings
	}
	form := registry.SignInPlanes{FormSignIn: true, SingleSignOnMounted: true}

	severity, state, text, count, warnings := check(form, formAdminWorld{provider: true, sealed: 2})
	if severity != "warn" || state != registry.PostureStateAttention || count != 2 || warnings != 1 {
		t.Fatalf("key off, a provider, two sealed credentials: %s %s %d (warnings %d)", severity, state, count, warnings)
	}
	if !strings.Contains(text, "refuse_form_admin") {
		t.Fatalf("the warning does not name the key: %q", text)
	}
	if _, state, _, _, warnings := check(form, formAdminWorld{refuse: true, provider: true, sealed: 2}); state != registry.PostureStatePass || warnings != 0 {
		t.Fatalf("key on: %s (warnings %d), want pass", state, warnings)
	}
	// OIDC from the environment counts as an enabled provider.
	if _, state, _, _, _ := check(registry.SignInPlanes{FormSignIn: true, SingleSignOnMounted: true, SingleSignOnFromEnvironment: true},
		formAdminWorld{sealed: 1}); state != registry.PostureStateAttention {
		t.Fatalf("OIDC from the environment, key off, a sealed credential: %s, want attention", state)
	}
	for name, c := range map[string]struct {
		planes registry.SignInPlanes
		world  formAdminWorld
	}{
		"Form sign-in off":     {registry.SignInPlanes{SingleSignOnMounted: true, SingleSignOnFromEnvironment: true}, formAdminWorld{provider: true, sealed: 1}},
		"no identity provider": {form, formAdminWorld{sealed: 1}},
		"no sealed credential": {form, formAdminWorld{provider: true}},
		// A provider enabled in the console after a Form-only boot: Form is
		// still the sign-in plane, as the refusal reads it.
		"single sign-on not mounted": {registry.SignInPlanes{FormSignIn: true}, formAdminWorld{provider: true, sealed: 1}},
	} {
		if _, state, _, _, _ := check(c.planes, c.world); state != registry.PostureStatePass {
			t.Errorf("%s: %s, want pass", name, state)
		}
	}
}
