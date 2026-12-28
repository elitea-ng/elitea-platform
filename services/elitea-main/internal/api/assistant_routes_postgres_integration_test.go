package api

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.
//
// The routes of the console assistant, driven through the composed routers
// (ADR-0064 section 4, issue 3831). The three panel routes and the events route
// are not on the administration surface (they decide for themselves, see
// administration_surface_test.go: declaredWithoutDecision), so this file is the
// pin of who gets which answer:
//
//   - TestTheRoutesOfTheConsoleAssistantAnswerAsPinned drives every route under
//     /api/v2/console/assistant, found by walking the routers, as each built-in
//     administration role, as a member with no role, and with no credential, with
//     the switch off and on. A route without a driver fails the test, so a new
//     route cannot arrive without a row.
//   - TestTheGenericProjectRoutesRefuseTheHiddenProject drives every project
//     route that is not the console's, with the hidden project in its path, as the
//     panel's own person, as a second administrator and as a super administrator.
//
// Regenerate the pin with UPDATE_GOLDEN=1 and read every changed line.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/oapiserver"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

const assistantRoutesPrefix = "/api/v2/console/assistant"

// assistantAnswer is "<status> <code>" of a response: the registered code of
// the refusal when it carries one.
func assistantAnswer(recorder *httptest.ResponseRecorder) string {
	body := recorder.Body.String()
	if i := strings.Index(body, `"code":"`); i >= 0 {
		rest := body[i+len(`"code":"`):]
		if j := strings.Index(rest, `"`); j >= 0 {
			return fmt.Sprintf("%d %s", recorder.Code, rest[:j])
		}
	}
	return fmt.Sprintf("%d", recorder.Code)
}

// assistantActor is one column: an account holding one administration role, or
// none (a member), or no credential at all.
type assistantActor struct {
	name, role string
	id         objectids.UserID
}

func assistantActors() []assistantActor {
	roles := []string{
		adminaccess.RoleSuperAdmin, adminaccess.RoleAdmin, adminaccess.RoleLLMManager,
		adminaccess.RoleProjectAdministrator, adminaccess.RoleSecurityAuditor, adminaccess.RoleEmergencyAccess,
	}
	actors := make([]assistantActor, 0, len(roles)+1)
	for i, role := range roles {
		actors = append(actors, assistantActor{name: role, role: role, id: objectids.UserIDFromTestNumber(uint64(9501 + i))})
	}
	return append(actors, assistantActor{name: "member_no_role", id: objectids.UserIDFromTestNumber(9599)})
}

func (a assistantActor) user() auth.User {
	return auth.User{ID: a.id.String(), UserID: a.id.String(), Email: a.name + "@autotest.local"}
}

func seedAssistantActors(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, a := range assistantActors() {
		if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, $3)`, a.id, a.user().Email, a.name); err != nil {
			t.Fatalf("seed %s: %v", a.name, err)
		}
		if a.role == "" {
			continue
		}
		if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = $2`, a.id, a.role); err != nil {
			t.Fatalf("give %s its role: %v", a.name, err)
		}
	}
}

// makeHidden marks project 2 as the console assistant's hidden project.
func makeHidden(t *testing.T, pool *pgxpool.Pool) objectids.ProjectID {
	t.Helper()
	hidden := projectOf(2)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO elitea_auth.admin_assistant_project (project_guid, ready_at) VALUES ($1, now())`, hidden); err != nil {
		t.Fatalf("mark the hidden project: %v", err)
	}
	return hidden
}

func consoleRouter(pool *pgxpool.Pool, user auth.User, configure func(*RouterConfig)) http.Handler {
	cfg := RouterConfig{
		Pool:               pool,
		SkillsRepo:         struct{ v2skills.Repository }{},
		SessionSecret:      consoleTestSessionSecret,
		Auth:               AuthDeps{SessionStore: consoleTestSessions},
		AuthValidator:      testTokenValidator{user: user},
		PrincipalValidator: testPrincipalValidator{},
	}
	if configure != nil {
		configure(&cfg)
	}
	return NewRouter(cfg)
}

func patternsOf(t *testing.T, router http.Handler, keep func(method, path string) bool) []string {
	t.Helper()
	routes, err := oapiserver.CollectRoutes(router.(chi.Routes))
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, pattern := range routes.Patterns() {
		method, path, _ := strings.Cut(pattern, " ")
		if keep(method, path) {
			kept = append(kept, pattern)
		}
	}
	sort.Strings(kept)
	return slices.Compact(kept)
}

// assistantDrivers say how each route under /console/assistant is called.
var assistantDrivers = map[string]func(hidden objectids.ProjectID) (path, body string){
	"POST " + assistantRoutesPrefix + "/panels": func(objectids.ProjectID) (string, string) {
		return assistantRoutesPrefix + "/panels", ""
	},
	"DELETE " + assistantRoutesPrefix + "/panels/{panelID}": func(objectids.ProjectID) (string, string) {
		return assistantRoutesPrefix + "/panels/00000000-0000-4000-8000-0000000000aa", ""
	},
	"POST " + assistantRoutesPrefix + "/panels/{panelID}/turns": func(objectids.ProjectID) (string, string) {
		return assistantRoutesPrefix + "/panels/00000000-0000-4000-8000-0000000000aa/turns", `{"message":"hello"}`
	},
	"GET " + ConsoleAssistantEventsPath: func(hidden objectids.ProjectID) (string, string) {
		return assistantRoutesPrefix + "/turns/" + hidden.String() + "/execution-1/events", ""
	},
}

func TestTheRoutesOfTheConsoleAssistantAnswerAsPinned(t *testing.T) {
	t.Setenv(publicproject.Canonical, projectOf(1).String())
	pool := newCredentialJourneyPool(t)
	seedAssistantActors(t, pool)
	hidden := makeHidden(t, pool)
	agenticadmin.WirePool(pool, func(string) (string, bool) { return "", false }, nil)
	t.Cleanup(func() { agenticadmin.Wire(nil, false, nil) })

	const secret = "assistant-routes-session-secret"
	events := func(actor *assistantActor) http.Handler {
		stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		principal := productionRuntimePrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
		routes, err := NewProductionRuntimeRoutes(stub, stub, principal, apimw.AuthConfig{SessionSecret: secret})
		if err != nil {
			t.Fatal(err)
		}
		routes.WithConsoleAssistantEvents(stub)
		return NewRouter(RouterConfig{ProductionRuntime: routes})
	}

	// The routes come from the routers, not from this file.
	under := func(_, path string) bool { return strings.HasPrefix(path, assistantRoutesPrefix) }
	patterns := patternsOf(t, consoleRouter(pool, assistantActors()[0].user(), nil), under)
	patterns = slices.Compact(slices.Sorted(slices.Values(append(patterns, patternsOf(t, events(nil), under)...))))
	if len(patterns) < 4 {
		t.Fatalf("the routers hold %d routes under %s: %v", len(patterns), assistantRoutesPrefix, patterns)
	}
	for _, pattern := range patterns {
		if assistantDrivers[pattern] == nil {
			t.Errorf("%s is a route of the console assistant with no row in the pin: add its driver", pattern)
		}
	}

	var out strings.Builder
	out.WriteString("# The answers of the console assistant's routes (assistant_routes_postgres_integration_test.go).\n")
	out.WriteString("# state route principal answer\n")
	for _, state := range []string{"switched_off", "switched_on"} {
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.platform_config WHERE section = $1`, agenticadmin.Section)
		if state == "switched_on" {
			for _, key := range []string{agenticadmin.KeyEnabled, agenticadmin.KeyAssistantEnabled} {
				if _, err := pool.Exec(context.Background(), `INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ($1, $2, 'true'::jsonb, now() AT TIME ZONE 'UTC')`, agenticadmin.Section, key); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, pattern := range patterns {
			driver := assistantDrivers[pattern]
			if driver == nil {
				continue
			}
			method, _, _ := strings.Cut(pattern, " ")
			path, body := driver(hidden)
			isEvents := strings.HasSuffix(pattern, "/events")
			call := func(router http.Handler, mutate func(*http.Request)) string {
				request := httptest.NewRequest(method, path, strings.NewReader(body))
				if body != "" {
					request.Header.Set("Content-Type", "application/json")
				}
				if mutate != nil {
					mutate(request)
				}
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, request)
				return assistantAnswer(recorder)
			}
			for _, actor := range assistantActors() {
				var answer string
				if isEvents {
					answer = call(events(&actor), func(r *http.Request) {
						r.AddCookie(&http.Cookie{Name: "elitea_session", Value: sessionToken(secret, actor.id.String())})
					})
				} else {
					answer = call(asConsoleSession(consoleRouter(pool, actor.user(), nil), actor.user()), nil)
				}
				fmt.Fprintf(&out, "%s %s %s %s\n", state, pattern, actor.name, answer)
			}
			var anonymous string
			if isEvents {
				anonymous = call(events(nil), nil)
			} else {
				anonymous = call(consoleRouter(pool, auth.User{}, nil), nil)
			}
			fmt.Fprintf(&out, "%s %s %s %s\n", state, pattern, "no_credential", anonymous)
		}
	}

	const file = "testdata/assistant_routes_matrix.txt"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(file, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil || string(want) != out.String() {
		t.Errorf("%s is not as the routers answer (read error: %v); the answers are:\n%s", file, err, out.String())
	}
}

// The generic project routes never serve the hidden project: not to the
// person whose panel it is, not to a second administrator, not to a super
// administrator. Every project route that is not the console's is asked, so a
// route added later is asked too.
func TestTheGenericProjectRoutesRefuseTheHiddenProject(t *testing.T) {
	t.Setenv(publicproject.Canonical, projectOf(1).String())
	pool := newCredentialJourneyPool(t)
	seedAssistantActors(t, pool)
	hidden := makeHidden(t, pool)
	actors := map[string]assistantActor{}
	for _, a := range assistantActors() {
		actors[a.name] = a
	}
	// The panel's own person holds the llm_manager role; the others are a second
	// administrator and a super administrator.
	persons := []assistantActor{actors[adminaccess.RoleLLMManager], actors[adminaccess.RoleAdmin], actors[adminaccess.RoleSuperAdmin]}
	configure := func(cfg *RouterConfig) { cfg.ConvsRepo = dbrepos.NewConversationsRepo(pool) }

	projectRoute := func(method, path string) bool {
		return strings.HasPrefix(path, "/api/v2/") && !strings.HasPrefix(path, "/api/v2/console/") &&
			strings.Contains(strings.ToLower(path), "{projectid}")
	}
	patterns := patternsOf(t, consoleRouter(pool, persons[0].user(), configure), projectRoute)
	if len(patterns) < 50 {
		t.Fatalf("only %d project routes were found: the walk is not reading the router", len(patterns))
	}
	// The named routes of a chat: the conversation list and one conversation, its
	// messages, the predict of a message.
	named := []string{
		"GET /api/v2/elitea_core/conversations/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/conversations/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/conversation/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation_export/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation_runs/prompt_lib/{projectID}/{conversationUUID}",
		"GET /api/v2/elitea_core/messages/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/message/prompt_lib/{projectID}/{messageID}",
		"POST /api/v2/elitea_core/predict_llm/prompt_lib/{projectID}",
	}
	for _, want := range named {
		found := false
		for _, pattern := range patterns {
			found = found || pattern == want
		}
		if !found {
			t.Errorf("%s is not a route of the router any more: name the route that replaced it", want)
		}
	}

	filler := "00000000-0000-4000-8000-0000000000bb"
	fill := func(pattern string) (method, path string) {
		method, path, _ = strings.Cut(pattern, " ")
		var out []string
		for _, segment := range strings.Split(path, "/") {
			switch {
			case strings.EqualFold(segment, "{projectID}"):
				segment = hidden.String()
			case strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"):
				segment = filler
			}
			out = append(out, segment)
		}
		return method, strings.Join(out, "/")
	}
	// Routes that answer a caller of the administration surface about any project
	// by a central permission, or a list that holds no project data. None reads a
	// conversation, a message or an execution.
	servesAnyProject := func(pattern string) bool {
		return strings.Contains(pattern, "/elitea_core/project_budget/console/") ||
			strings.Contains(pattern, "/elitea_core/user_budget/console/") ||
			strings.Contains(pattern, "/elitea_core/user_budgets/console/") ||
			strings.Contains(pattern, "/auth/permissions/prompt_lib/") ||
			strings.Contains(pattern, "/elitea_core/permissions/prompt_lib/") ||
			strings.Contains(pattern, "/elitea_core/agent_categories/prompt_lib/") ||
			strings.Contains(pattern, "/elitea_core/default_icons/prompt_lib/")
	}
	// The permission the generic execution events route asks (the decisive layer
	// of public_authorizer.go AuthorizeExecutionEvents): nobody holds it in the
	// hidden project, the panel's own person, a second administrator and a super
	// administrator alike.
	resolver := legacyrbac.NewPostgresResolver(pool)
	for _, person := range persons {
		resolution, err := resolver.ResolvePermissions(context.Background(), person.user(), auth.PermissionModeDefault, hidden.String())
		if err == nil && slices.Contains(resolution.Permissions, "models.chat.messages.create") {
			t.Errorf("%s holds models.chat.messages.create in the hidden project: the execution events route would serve it", person.name)
		}
		if err == nil && len(resolution.Permissions) > 0 {
			t.Errorf("%s holds %v in the hidden project", person.name, resolution.Permissions)
		}
	}
	for _, person := range persons {
		router := asConsoleSession(consoleRouter(pool, person.user(), configure), person.user())
		for _, pattern := range patterns {
			method, path := fill(pattern)
			request := httptest.NewRequest(method, path, strings.NewReader("{}"))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			isNamed := false
			for _, n := range named {
				isNamed = isNamed || n == pattern
			}
			switch {
			case (recorder.Code/100 == 2 || recorder.Code/100 == 3) && !servesAnyProject(pattern):
				t.Errorf("%s as %s served the hidden project: %d %s", pattern, person.name, recorder.Code, strings.TrimSpace(recorder.Body.String()))
			case isNamed && recorder.Code != http.StatusForbidden && recorder.Code != http.StatusNotFound && recorder.Code != http.StatusUnauthorized:
				t.Errorf("%s as %s answered %d, want a refusal (401, 403 or 404)", pattern, person.name, recorder.Code)
			}
		}
	}
}
