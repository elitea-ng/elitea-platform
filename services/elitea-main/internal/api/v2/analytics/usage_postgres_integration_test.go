package analytics_test

// The project analytics reads, against the REAL gateway schema.
//
// A 200 proves nothing here. This endpoint has shipped a 200 for its whole life
// while every query behind it raised undefined_table (#303), and the response
// was byte-identical for a busy project and a nonexistent one. So every case
// below asserts a FIGURE, and each figure is picked to be one the handler could
// not produce by accident:
//
//   - rows are planted for a NEIGHBOURING project and OUTSIDE the window, and
//     must be absent from every total — a query missing either predicate
//     produces a bigger, plausible number rather than an error;
//   - a user holding TWO roles in the project must count ONCE in the adoption
//     denominator, because membership is expressed as role grants;
//   - a request that resolved no model is counted in the totals and absent from
//     the per-model split, which is the one place those two disagree on purpose;
//   - the figures with no producer are asserted ABSENT, not zero.
//
// The schema comes from infradb.GatewayMigrationSQL() — the files production
// applies — so a column renamed there and not here fails at setup rather than
// passing against a hand-copied DDL.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/analytics"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

var (
	usageProjectID = objectids.ProjectIDFromTestNumber(41)
	usageOtherID   = objectids.ProjectIDFromTestNumber(42)
)

// usageNow pins the clock the default window is measured back from, so a run
// near midnight cannot land a fixture outside the window it then reads.
var usageNow = time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)

func usageRouter(pool *pgxpool.Pool) chi.Router {
	h := handler.NewHandler(repos.NewAnalyticsRepo(pool)).
		WithClock(func() time.Time { return usageNow })
	router := chi.NewRouter()
	router.Get("/analytics/prompt_lib/{projectID}", h.Usage)
	router.Get("/analytics_users/prompt_lib/{projectID}", h.Users)
	router.Get("/analytics_agents/prompt_lib/{projectID}", h.Agents)
	router.Get("/analytics_tools/prompt_lib/{projectID}", h.Tools)
	return router
}

// plantRequest writes one row of the gateway's request log.
//
// userID 0 means NULL — 0099 stores NULL when no member resolved, and "no
// member" and "member 0" are different claims.
func plantRequest(
	t *testing.T, pool *pgxpool.Pool,
	projectID objectids.ProjectID, userID objectids.UserID, at time.Time, model, provider string,
	promptTokens, completionTokens int64,
) {
	t.Helper()
	var user any
	if userID != (objectids.UserID{}) {
		user = userID
	}
	_, err := pool.Exec(context.Background(), `
INSERT INTO gateway.llm_request_logs
    (project_id, user_id, occurred_at, route, method, status,
     duration_ms, provider, model, streaming, prompt_tokens, completion_tokens)
VALUES ($1, $2, $3, '/llm/v1/chat/completions', 'POST', 200, 120, $4, $5, false, $6, $7)`,
		projectID, user, at, provider, model, promptTokens, completionTokens)
	if err != nil {
		t.Fatalf("plant request log row: %v", err)
	}
}

// plantFailure writes a request that FAILED: a status the error predicate
// matches, an error code the gateway assigned, and a duration.
//
// A separate helper from plantRequest because the health reads exist for
// exactly these rows, and every other table in this platform is blind to them
// — the billing ledger is written from a delta that rides only a BILLED
// request, so nothing there records a refusal or an upstream failure.
func plantFailure(
	t *testing.T, pool *pgxpool.Pool,
	projectID objectids.ProjectID, userID objectids.UserID, at time.Time, model, provider string,
	status int, errorCode string, durationMS int, streaming bool,
) {
	t.Helper()
	var user any
	if userID != (objectids.UserID{}) {
		user = userID
	}
	_, err := pool.Exec(context.Background(), `
INSERT INTO gateway.llm_request_logs
    (project_id, user_id, occurred_at, route, method, status,
     duration_ms, provider, model, streaming, error_code, prompt_tokens, completion_tokens)
VALUES ($1, $2, $3, '/llm/v1/chat/completions', 'POST', $4, $5, $6, $7, $8, $9, 0, 0)`,
		projectID, user, at, status, durationMS, provider, model, streaming, errorCode)
	if err != nil {
		t.Fatalf("plant failed request: %v", err)
	}
}

// plantLatency writes a SUCCESSFUL request with a chosen duration and response
// kind, for the latency assertions.
func plantLatency(
	t *testing.T, pool *pgxpool.Pool,
	projectID objectids.ProjectID, at time.Time, model, provider string, durationMS int, streaming bool,
) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO gateway.llm_request_logs
    (project_id, user_id, occurred_at, route, method, status,
     duration_ms, provider, model, streaming, prompt_tokens, completion_tokens)
VALUES ($1, '00000000-0000-0000-0000-000000000007', $2, '/llm/v1/chat/completions', 'POST', 200, $3, $4, $5, $6, 1, 1)`,
		projectID, at, durationMS, provider, model, streaming)
	if err != nil {
		t.Fatalf("plant latency row: %v", err)
	}
}

// plantMembership creates the identity tables this service does not own and
// grants a project role, so the adoption denominator has something to count.
//
// THE TABLE MATTERS. Membership is public.auth_core__project_user_role, keyed
// (project_id, user_id, role_id). public.auth_core__user_role is the CENTRAL
// grant table: it has no project column, and its role_id references
// auth_core__role rather than auth_core__project_role. This fixture used to
// write the central table and the query used to read it, so the pair agreed
// with each other and with nothing else — the shape both halves of a defect
// take when the fixture is written from the query.
//
// The column list is the one internal/infra/db/migrations/001_initial.sql
// declares.
func plantMembership(t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID, grants map[int][]string) {
	t.Helper()
	plantMembershipWithEmails(t, pool, projectID, grants, nil)
}

// plantMembershipWithEmails is plantMembership with chosen addresses, for the
// system-user exclusion (an address ending in @centry.user).
func plantMembershipWithEmails(
	t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID,
	grants map[int][]string, emails map[int]string,
) {
	t.Helper()
	ctx := context.Background()
	for userID, roles := range grants {
		email := fmt.Sprintf("user%d@example.com", userID)
		if chosen, ok := emails[userID]; ok {
			email = chosen
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, $3)
ON CONFLICT (id) DO NOTHING`,
			objectids.UserIDFromTestNumber(uint64(userID)), email, fmt.Sprintf("User %d", userID)); err != nil {
			t.Fatalf("plant user: %v", err)
		}
		for _, role := range roles {
			var roleID objectids.RoleID
			if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, $2)
ON CONFLICT (project_id, name) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
				projectID, role).Scan(&roleID); err != nil {
				t.Fatalf("plant role: %v", err)
			}
			if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
VALUES ($1, $2, $3)`,
				projectID, objectids.UserIDFromTestNumber(uint64(userID)), roleID); err != nil {
				t.Fatalf("plant grant: %v", err)
			}
		}
	}
}

func usageGet(t *testing.T, router chi.Router, target string) (int, map[string]any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	decoder := json.NewDecoder(recorder.Body)
	decoder.UseNumber()
	payload := map[string]any{}
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode (status %d): %v", recorder.Code, err)
	}
	return recorder.Code, payload
}

func wantNumber(t *testing.T, where map[string]any, field, want string) {
	t.Helper()
	number, ok := where[field].(json.Number)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON number", field, where[field])
	}
	if number.String() != want {
		t.Fatalf("%s = %s, want %s", field, number, want)
	}
}

func newUsageEnvironment(t *testing.T) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newCostsPool(t)
	return pool, usageRouter(pool)
}

/* ── the overview ──────────────────────────────────────────────────────── */

func TestUsageReportsWhatTheGatewayLogged(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	inWindow := usageNow.Add(-24 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), inWindow, "gpt-4o", "openai", 100, 20)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), inWindow, "gpt-4o", "openai", 50, 10)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(8), inWindow, "claude-opus-5", "anthropic", 300, 40)

	// The three rows that must NOT be counted, each defeating a different
	// predicate. A query missing one of them still answers 200 with a larger
	// number, which is why they are here and not in a separate case.
	plantRequest(t, pool, usageOtherID, objectids.UserIDFromTestNumber(7), inWindow, "gpt-4o", "openai", 999, 999)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-40*24*time.Hour), "gpt-4o", "openai", 999, 999)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(time.Hour), "gpt-4o", "openai", 999, 999)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}

	kpis, ok := body["kpis"].(map[string]any)
	if !ok {
		t.Fatalf("no kpis: %v", body)
	}
	wantNumber(t, kpis, "llm_calls", "3")
	wantNumber(t, kpis, "total_tokens", "520") // 120 + 60 + 340
	wantNumber(t, kpis, "ai_active_users", "2")

	// Two (provider, model) pairs, busiest first.
	models, ok := body["models"].([]any)
	if !ok || len(models) != 2 {
		t.Fatalf("models = %#v, want 2 rows", body["models"])
	}
	first, _ := models[0].(map[string]any)
	if first["model"] != "gpt-4o" || first["provider"] != "openai" {
		t.Fatalf("busiest model row = %v", first)
	}
	wantNumber(t, first, "run_count", "2")
	wantNumber(t, first, "prompt_tokens", "150")
	wantNumber(t, first, "completion_tokens", "30")

	// Money is /analytics_costs' to report, and a per-model cost has no
	// producer at all. Neither may appear here as a zero.
	if _, present := first["total_cost"]; present {
		t.Errorf("a per-model total_cost appeared: %v", first)
	}
	for _, absent := range []string{"total_cost", "tool_runs", "chat_msgs", "agent_runs", "unique_users"} {
		if v, present := kpis[absent]; present {
			t.Errorf("kpis.%s = %v, but nothing in this platform produces it", absent, v)
		}
	}
}

// A request that never resolved a model is real traffic and is counted, but it
// is not a model's usage. The two must disagree in exactly this one way.
func TestUnresolvedModelCountsInTotalsAndNotInTheModelSplit(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-2 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 10, 10)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "", "", 0, 0) // refused before model resolution

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	kpis, _ := body["kpis"].(map[string]any)

	wantNumber(t, kpis, "llm_calls", "2")
	models, _ := body["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %#v, want exactly the one resolved model", body["models"])
	}
}

/* ── adoption ──────────────────────────────────────────────────────────── */

// The denominator counts MEMBERS, not role grants. One member holding two roles
// is one member; counting grants inflates the denominator and understates
// adoption, and the result is a plausible smaller percentage rather than an
// error.
func TestAdoptionRateCountsAMemberOnceWhateverTheirRoles(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{
		7:  {"admin", "editor"}, // two grants, one member
		8:  {"viewer"},
		9:  {"viewer"},
		10: {"viewer"},
	})
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	kpis, _ := body["kpis"].(map[string]any)

	wantNumber(t, kpis, "total_project_users", "4")
	wantNumber(t, kpis, "ai_active_users", "1")
	wantNumber(t, kpis, "adoption_rate", "25")
}

// The Users tab's cap must be VISIBLE. The client paginates and searches
// client-side over the array it receives, so a silent cut would present the
// busiest N callers as the whole membership, with a working pagination footer
// and a count label, and nothing anywhere able to tell the difference.
func TestUserListReportsWhenItWasCut(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 1, 1)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s", usageProjectID))
	// Present and false, not absent: an absent flag reads as false and is
	// indistinguishable from a server that does not send one.
	if truncated, ok := body["truncated"].(bool); !ok || truncated {
		t.Fatalf("truncated = %#v, want false for a one-row list", body["truncated"])
	}
}

// A rate whose numerator is drawn from a different population than its
// denominator is not a rate. Callers include identities the membership table
// does not contain — a removed member, a global administrator, a service token
// — so dividing every caller by the member count reports above 100% as a matter
// of course. Measured before the fix: 3 callers, 1 member, "adoption_rate: 300"
// and a tile reading "3 of 1, ↑300% adoption".
func TestAdoptionRateCountsOnlyMembersInItsNumerator(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}})
	at := usageNow.Add(-time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 1, 1)  // a member
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(90), at, "gpt-4o", "openai", 1, 1) // not a member
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(91), at, "gpt-4o", "openai", 1, 1) // not a member

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	kpis, _ := body["kpis"].(map[string]any)

	// Every caller is still reported — it is a true figure about real usage.
	wantNumber(t, kpis, "ai_active_users", "3")
	wantNumber(t, kpis, "total_project_users", "1")
	// The intersection, and therefore a rate that cannot exceed 100%.
	wantNumber(t, kpis, "active_project_members", "1")
	wantNumber(t, kpis, "adoption_rate", "100")
}

// The membership tables and `public.auth_core__user` are created by DIFFERENT
// corpora, so a database can hold the role tables and not the user table.
//
// This is the state that cost a figure. `userIdentities` tolerated the 42P01
// from the missing user table — but every statement in GetUsageSummary runs in
// ONE transaction, and a failed statement aborts it: the adoption probe that
// ran next answered 25P02, reported "absent", and a project with a populated
// membership table lost its denominator and its rate entirely.
//
// TestMissingMembershipTablesDoNotFailTheRead cannot catch this: it has none of
// the three tables, so the denominator would be absent either way.
func TestMembershipSurvivesAnAbsentUserTable(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}, 8: {"viewer"}, 9: {"viewer"}})
	// The user table goes, the role tables stay.
	if _, err := pool.Exec(context.Background(), "DROP TABLE public.auth_core__user CASCADE"); err != nil {
		t.Fatalf("drop user table: %v", err)
	}
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 5, 5)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	kpis, _ := body["kpis"].(map[string]any)

	// The denominator is measurable and must be measured: only the DISPLAY
	// NAMES were unavailable.
	wantNumber(t, kpis, "total_project_users", "3")
	wantNumber(t, kpis, "active_project_members", "1")
	wantNumber(t, kpis, "adoption_rate", "33.3")

	// And the statement after the failure still ran — the leaderboard is
	// present, just without emails.
	top, ok := body["top_ai_users"].([]any)
	if !ok || len(top) != 1 {
		t.Fatalf("top_ai_users = %#v, want the row without its email", body["top_ai_users"])
	}
	if row, _ := top[0].(map[string]any); row["email"] != "" {
		t.Fatalf("email = %v, want empty", row["email"])
	}
}

// The identity tables belong to another corpus and a Go-bootstrapped database
// has neither. Their absence must cost the response its DENOMINATOR and
// nothing else — not the whole read.
func TestMissingMembershipTablesDoNotFailTheRead(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 5, 5)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d with no identity tables: %v", status, body)
	}
	kpis, _ := body["kpis"].(map[string]any)
	wantNumber(t, kpis, "llm_calls", "1")
	for _, absent := range []string{"total_project_users", "adoption_rate", "active_project_members"} {
		if v, present := kpis[absent]; present {
			t.Errorf("kpis.%s = %v with no membership source", absent, v)
		}
	}
}

// Membership is auth_core__project_user_role, and a CENTRAL grant must not
// answer for it.
//
// The old query joined public.auth_core__user_role to
// public.auth_core__project_role on `project_role.id = user_role.role_id`.
// Those ids come from two unrelated SERIAL sequences over two unrelated tables:
// auth_core__user_role.role_id references auth_core__role, which has no project
// column at all. So the denominator counted whoever happened to hold a central
// role whose id collided with a project role id — and missed every real member.
// Measured on a fresh install: the tile read "AI ACTIVE 1 of 0 members" on a
// personal project whose one member was the caller.
func TestAdoptionIgnoresACollidingCentralRoleGrant(t *testing.T) {
	pool, router := newUsageEnvironment(t)
	ctx := context.Background()

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}})
	// The central table, holding a grant for a NON-member whose role id is one
	// of this project's role ids. This is the row the old join counted.
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.auth_core__user_role (
		id SERIAL PRIMARY KEY, user_id UUID NOT NULL, role_id UUID NOT NULL)`); err != nil {
		t.Fatalf("create central role table: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, name)
VALUES ('00000000-0000-0000-0000-000000000090', 'user90@example.com', 'User 90') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("plant the non-member: %v", err)
	}
	// A central role that has the id of a project role.
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__role (id, name, mode)
SELECT id, 'colliding-role', 'default' FROM public.auth_core__project_role WHERE project_id = $1 LIMIT 1`,
		usageProjectID); err != nil {
		t.Fatalf("plant the central role: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT '00000000-0000-0000-0000-000000000090', id FROM public.auth_core__project_role WHERE project_id = $1 LIMIT 1`,
		usageProjectID); err != nil {
		t.Fatalf("plant colliding central grant: %v", err)
	}
	at := usageNow.Add(-time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 1, 1)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(90), at, "gpt-4o", "openai", 1, 1)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	kpis, _ := body["kpis"].(map[string]any)

	// One member: user 7. User 90 holds a central grant and no membership row.
	wantNumber(t, kpis, "total_project_users", "1")
	wantNumber(t, kpis, "active_project_members", "1")
	wantNumber(t, kpis, "ai_active_users", "2")
	wantNumber(t, kpis, "adoption_rate", "100")
}

// A project's own system account is a member row and is not a person.
//
// Provisioning grants it the `system` project role (createSystemUser), and the
// Users page hides it with `email NOT LIKE '%@centry.user'`. A denominator that
// counted it would put one member on this tile that the page beside it does not
// list — on a personal project, "1 of 2" where the truth is "1 of 1".
func TestAdoptionExcludesTheProjectSystemUser(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembershipWithEmails(t, pool, usageProjectID,
		map[int][]string{7: {"admin"}, 12: {"system"}},
		map[int]string{12: "system_user_41@centry.user"})
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	kpis, _ := body["kpis"].(map[string]any)

	wantNumber(t, kpis, "total_project_users", "1")
	wantNumber(t, kpis, "adoption_rate", "100")
}

// A denominator of zero is not a denominator.
//
// The tile prints the caller count over this figure: "AI ACTIVE 1 of 0
// members". One caller cannot be one of none, so the pair says the membership
// source did not describe this project rather than describing it. The response
// omits both figures, and the tile then reports the caller count alone.
func TestMembershipPairIsAbsentWhenTheProjectHasNoMembers(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	// The tables exist and hold a member of a DIFFERENT project.
	plantMembership(t, pool, usageOtherID, map[int][]string{7: {"admin"}})
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	kpis, _ := body["kpis"].(map[string]any)

	wantNumber(t, kpis, "ai_active_users", "1")
	for _, absent := range []string{"total_project_users", "active_project_members", "adoption_rate"} {
		if v, present := kpis[absent]; present {
			t.Errorf("kpis.%s = %v for a project with no members: "+
				"the tile then renders \"1 of 0\"", absent, v)
		}
	}
}

/* ── the users tab ─────────────────────────────────────────────────────── */

func TestUserActivityRanksByCallsAndResolvesIdentity(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}, 8: {"viewer"}})
	at := usageNow.Add(-3 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(8), at, "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at.Add(time.Minute), "gpt-4o", "openai", 10, 5)
	// A request with no resolved member. It is real traffic, but "no member" is
	// not a user to put on a leaderboard.
	plantRequest(t, pool, usageProjectID, objectids.UserID{}, at, "gpt-4o", "openai", 99, 99)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	items, ok := body["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("items = %#v, want 2 users", body["items"])
	}
	top, _ := items[0].(map[string]any)
	if top["user_id"] != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("leaderboard is not ordered by calls: %v", items)
	}
	wantNumber(t, top, "run_count", "2")
	wantNumber(t, top, "total_tokens", "30")
	if top["email"] != "user7@example.com" {
		t.Fatalf("identity not resolved: %v", top)
	}
}

// Same read with no identity tables: the numbers survive, only the decoration
// is lost. Failing the whole read because a display name is unavailable is the
// defect this asserts against.
func TestUserActivitySurvivesMissingIdentityTables(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 4, 4)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d with no identity tables: %v", status, body)
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %#v, want the row without its email", body["items"])
	}
	row, _ := items[0].(map[string]any)
	wantNumber(t, row, "run_count", "1")
	if row["email"] != "" {
		t.Fatalf("email = %v, want empty", row["email"])
	}
}

/* ── one person's detail (ADR-0058 E10.6, issue 2478) ──────────────────── */

// userDetailDays decodes daily_usage into date -> point.
func userDetailDays(t *testing.T, body map[string]any) map[string]map[string]any {
	t.Helper()
	rows, ok := body["daily_usage"].([]any)
	if !ok {
		t.Fatalf("daily_usage = %#v, want an array", body["daily_usage"])
	}
	days := map[string]map[string]any{}
	for _, row := range rows {
		point, _ := row.(map[string]any)
		date, _ := point["date"].(string)
		days[date] = point
	}
	return days
}

// The detail used to be a stub of empty lists: a person with model calls on two
// days read as having done nothing. It now counts their calls per UTC day,
// names them, and says the tool dimension is not recorded on a database that
// has no tool-call table rather than showing an empty list.
func TestUserDetailCountsThePersonsCallsPerDay(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}, 8: {"viewer"}})
	today := usageNow.Add(-3 * time.Hour)
	yesterday := usageNow.Add(-27 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), today, "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), today.Add(time.Minute), "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), yesterday, "gpt-4o", "openai", 10, 5)
	// Someone else's call, the same person in another project, and a call
	// outside the window: none of them is this person's activity here.
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(8), today, "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageOtherID, objectids.UserIDFromTestNumber(7), today, "gpt-4o", "openai", 10, 5)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-30*24*time.Hour), "gpt-4o", "openai", 10, 5)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s?user_id=00000000-0000-0000-0000-000000000007", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	if body["entity_name"] != "User 7" {
		t.Fatalf("entity_name = %v, want the display name", body["entity_name"])
	}
	days := userDetailDays(t, body)
	if len(days) != 2 {
		t.Fatalf("daily_usage = %v, want two days", body["daily_usage"])
	}
	wantNumber(t, days["2026-08-20"], "llm", "2")
	wantNumber(t, days["2026-08-19"], "llm", "1")
	if _, present := days["2026-08-20"]["tool"]; present {
		t.Fatalf("an unrecorded tool series is reported as a count: %v", days["2026-08-20"])
	}
	if body["tool_dimension_available"] != false {
		t.Fatalf("tool_dimension_available = %v with no tool-call table", body["tool_dimension_available"])
	}
	if _, present := body["tools"]; present {
		t.Fatalf("tools is present for an unrecorded dimension: %v", body["tools"])
	}
	if _, present := body["agents"]; present && body["agent_dimension_available"] != true {
		t.Fatalf("agents is present while agent_dimension_available is %v", body["agent_dimension_available"])
	}
}

// plantToolCallRecords creates the tool-call table and the migration ledger row
// the availability rule reads. The column lists are shared migration 0119's and
// the migration kernel's (0001).
func plantToolCallRecords(t *testing.T, pool *pgxpool.Pool, recordingSince time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE SCHEMA IF NOT EXISTS elitea_runtime`,
		`CREATE TABLE IF NOT EXISTS elitea_runtime.schema_migrations (
			target_kind TEXT NOT NULL, target_id TEXT NOT NULL, version BIGINT NOT NULL,
			name TEXT NOT NULL, checksum BYTEA NOT NULL, applied_at TIMESTAMPTZ NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS elitea_runtime.tool_call_records (
			id BIGSERIAL PRIMARY KEY, project_id BIGINT NOT NULL, source TEXT NOT NULL,
			source_ref TEXT NOT NULL, toolkit_id BIGINT, toolkit_name TEXT, toolkit_type TEXT,
			tool_name TEXT NOT NULL, started_at TIMESTAMPTZ NOT NULL, finished_at TIMESTAMPTZ,
			is_error BOOLEAN NOT NULL DEFAULT false, actor_user_id UUID, execution_id TEXT)`,
	} {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatalf("create tool-call table: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.schema_migrations (target_kind, target_id, version, name, checksum, applied_at)
VALUES ('shared', 'shared', 119, '0119_tool_call_records', decode(repeat('00', 32), 'hex'), $1)`,
		recordingSince); err != nil {
		t.Fatalf("plant ledger row: %v", err)
	}
}

func plantToolCall(t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID, actor any, tool, ref string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.tool_call_records
    (project_id, source, source_ref, toolkit_id, tool_name, started_at, finished_at, actor_user_id)
VALUES ($1, 'explicit_run', $2, '00000000-0000-4000-8000-000000000003'::uuid, $3, $4::timestamptz, $4::timestamptz + interval '200 milliseconds', $5::uuid)`,
		projectID, ref, tool, at, actor); err != nil {
		t.Fatalf("plant tool call: %v", err)
	}
}

// A person with tool-call records gets them in `tools`, and the daily series
// carries their tool calls per day beside their model calls. Another person's
// calls and an agent turn's actorless call are not theirs.
func TestUserDetailListsThePersonsToolCalls(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"admin"}})
	plantToolCallRecords(t, pool, usageNow.Add(-60*24*time.Hour))
	today := usageNow.Add(-2 * time.Hour)
	yesterday := usageNow.Add(-26 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), today, "gpt-4o", "openai", 1, 1)
	plantToolCall(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), "list_issues", "run-1", today)
	plantToolCall(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), "list_issues", "run-2", yesterday)
	plantToolCall(t, pool, usageProjectID, objectids.UserIDFromTestNumber(8), "create_issue", "run-3", today)
	plantToolCall(t, pool, usageProjectID, nil, "search", "41:run-a", today)
	plantToolCall(t, pool, usageOtherID, objectids.UserIDFromTestNumber(7), "list_issues", "run-4", today)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s?user_id=00000000-0000-0000-0000-000000000007", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	if body["tool_dimension_available"] != true {
		t.Fatalf("tool_dimension_available = %v, want true", body["tool_dimension_available"])
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v, want the person's one tool", body["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["tool_name"] != "list_issues" {
		t.Fatalf("tool = %v", tool)
	}
	wantNumber(t, tool, "run_count", "2")

	days := userDetailDays(t, body)
	if len(days) != 2 {
		t.Fatalf("daily_usage = %v, want two days (one with tool calls only)", body["daily_usage"])
	}
	wantNumber(t, days["2026-08-20"], "llm", "1")
	wantNumber(t, days["2026-08-20"], "tool", "1")
	wantNumber(t, days["2026-08-19"], "llm", "0")
	wantNumber(t, days["2026-08-19"], "tool", "1")
}

// The detail names only a person the project knows. An account with no
// activity here and no membership gets no entity_name, so the route cannot be
// walked id by id to read every account's name or email. A member with no
// activity in the window is still named.
func TestUserDetailNamesOnlyAPersonTheProjectKnows(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantMembership(t, pool, usageProjectID, map[int][]string{7: {"viewer"}})
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__user (id, email, name) VALUES ('00000000-0000-0000-0000-000000000009', 'stranger@example.com', 'Stranger')`); err != nil {
		t.Fatalf("plant stranger: %v", err)
	}
	// The stranger is active, but in ANOTHER project.
	plantRequest(t, pool, usageOtherID, objectids.UserIDFromTestNumber(9), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s?user_id=00000000-0000-0000-0000-000000000009", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	if body["entity_name"] != "" {
		t.Fatalf("entity_name = %v for an account this project does not know", body["entity_name"])
	}

	_, member := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s?user_id=00000000-0000-0000-0000-000000000007", usageProjectID))
	if member["entity_name"] != "User 7" {
		t.Fatalf("entity_name = %v for a member with no activity, want User 7", member["entity_name"])
	}
}

// Attributed traffic but no chat projection: no execution maps to an agent,
// so the agent dimension is NOT RECORDED, never "this person used no agent".
func TestUserDetailAgentsUnrecordedWithoutTheChatProjection(t *testing.T) {
	pool, router := newUsageEnvironment(t)
	ctx := context.Background()
	for _, ddl := range []string{
		`ALTER TABLE gateway.llm_request_logs ADD COLUMN IF NOT EXISTS execution_id TEXT`,
		`CREATE SCHEMA IF NOT EXISTS elitea_runtime`,
		// The real table has many required columns; this test needs the
		// four it reads, so it swaps in a lean one.
		`DROP TABLE IF EXISTS elitea_runtime.execution_jobs CASCADE`,
		`CREATE TABLE elitea_runtime.execution_jobs (
			execution_id TEXT NOT NULL, generation INTEGER NOT NULL DEFAULT 1,
			capability_id TEXT NOT NULL, resource_project_id UUID, projection_project_id UUID)`,
	} {
		if _, err := pool.Exec(ctx, ddl); err != nil {
			t.Fatalf("schema: %v", err)
		}
	}
	// A converted catalog has the chat projection; the shape under test is a
	// project whose tenant has none.
	if _, err := pool.Exec(ctx, "DROP TABLE p_"+strings.ReplaceAll(usageProjectID.String(), "-", "")+".chat_message_group CASCADE"); err != nil {
		t.Fatalf("drop the chat projection: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.execution_jobs (execution_id, capability_id, resource_project_id, projection_project_id)
VALUES ('exec-1', 'agent.execute.application.v1', $1, $1)`, usageProjectID); err != nil {
		t.Fatalf("plant execution: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO gateway.llm_request_logs
    (project_id, user_id, occurred_at, route, method, status,
     duration_ms, provider, model, streaming, prompt_tokens, completion_tokens, execution_id)
VALUES ($1, '00000000-0000-0000-0000-000000000007', $2, '/llm/v1/chat/completions', 'POST', 200, 120, 'openai', 'gpt-4o', false, 1, 1, 'exec-1')`,
		usageProjectID, usageNow.Add(-time.Hour)); err != nil {
		t.Fatalf("plant attributed call: %v", err)
	}

	status, body := usageGet(t, router, fmt.Sprintf("/analytics_users/prompt_lib/%s?user_id=00000000-0000-0000-0000-000000000007", usageProjectID))
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, body)
	}
	if body["agent_dimension_available"] != false {
		t.Fatalf("agent_dimension_available = %v with no chat projection", body["agent_dimension_available"])
	}
	if _, present := body["agents"]; present {
		t.Fatalf("agents is present for an unrecorded dimension: %v", body["agents"])
	}
}

/* ── what is still refused ─────────────────────────────────────────────── */

// Agents and tools have no producer, and that must arrive as a FINAL answer.
// 500 invites every 5xx-retrying client to ask again for something the server
// has already decided it cannot give.
func TestAgentsAndToolsRefuseFinally(t *testing.T) {
	pool, router := newUsageEnvironment(t)
	// A converted catalog carries the runtime tables that feed both tabs; the
	// shape under test is a deployment without them.
	for _, table := range []string{"elitea_runtime.execution_jobs", "elitea_runtime.tool_call_records"} {
		if _, err := pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table+" CASCADE"); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)

	for _, path := range []string{"analytics_agents", "analytics_tools"} {
		status, body := usageGet(t, router, fmt.Sprintf("/%s/prompt_lib/%s", path, usageProjectID))
		if status != http.StatusNotImplemented {
			t.Errorf("%s answered %d, want 501", path, status)
		}
		if body["code"] != "no_data_source" {
			t.Errorf("%s carries code %v, want no_data_source", path, body["code"])
		}
		if _, present := body["items"]; present {
			t.Errorf("%s presents its refusal as data: %v", path, body)
		}
	}
}

// A number where a project GUID belongs answers like an unknown project: an
// empty answer, never a 400 of its own (ADR-0068). The caller learns nothing
// about which ids exist.
func TestANumberAsProjectIDAnswersLikeAnUnknownProject(t *testing.T) {
	_, router := newUsageEnvironment(t)

	for _, target := range []string{"/analytics/prompt_lib/0", "/analytics_users/prompt_lib/0"} {
		status, body := usageGet(t, router, target)
		if status != http.StatusOK && status != http.StatusNotFound {
			t.Errorf("%s answered %d, want 200 with nothing in it or 404 (body %v)", target, status, body)
		}
		if body["code"] == "bad_project_id" {
			t.Errorf("%s answered with its own bad-id code: %v", target, body)
		}
	}
}

/* ── health ────────────────────────────────────────────────────────────── */

// healthBlock pulls the health object out of a usage response.
func healthBlock(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	health, ok := body["health"].(map[string]any)
	if !ok {
		t.Fatalf("no health block in %v", body)
	}
	return health
}

// The Health tab's whole reason for existing: it reports the requests that
// FAILED. Nothing else in this platform records them — the billing ledger is
// written from a delta that rides only a billed request, so a call refused by a
// budget or failed upstream is absent from it entirely.
//
// The out-of-window and other-project rows are failures too, so a query that
// dropped either predicate reports a larger, entirely plausible error count
// rather than an error.
func TestHealthCountsTheFailuresNothingElseRecords(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-2 * time.Hour)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 10, 10)
	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 10, 10)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 429, "budget_exceeded", 12, false)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 502, "upstream_error", 900, false)

	// Neither of these may be counted.
	plantFailure(t, pool, usageOtherID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 500, "upstream_error", 5, false)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-40*24*time.Hour), "gpt-4o", "openai", 500, "upstream_error", 5, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	wantNumber(t, health, "requests", "4")
	wantNumber(t, health, "errors", "2")
	wantNumber(t, health, "error_rate", "50")

	// The gateway's own classification, most frequent first. Two distinct codes
	// with one row each, so the tie breaks alphabetically.
	codes, ok := health["by_error_code"].([]any)
	if !ok || len(codes) != 2 {
		t.Fatalf("by_error_code = %#v, want 2 rows", health["by_error_code"])
	}
	first, _ := codes[0].(map[string]any)
	if first["error_code"] != "budget_exceeded" {
		t.Fatalf("first error code = %v, want budget_exceeded", first["error_code"])
	}

	// The breakdown must account for every failure the headline counted.
	var sum int64
	for _, row := range codes {
		entry, _ := row.(map[string]any)
		n, _ := entry["requests"].(json.Number)
		parsed, _ := n.Int64()
		sum += parsed
	}
	if sum != 2 {
		t.Fatalf("by_error_code sums to %d, but the headline says 2 errors", sum)
	}
}

// A failure the gateway returned WITHOUT classifying is still a failure.
// Dropping those rows would make the breakdown disagree with the headline count
// — an operator reconciling the two would find errors that belong to no code.
func TestUnclassifiedFailuresAreReportedNotDropped(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-time.Hour)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "gpt-4o", "openai", 404, "", 3, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	wantNumber(t, health, "errors", "1")
	codes, _ := health["by_error_code"].([]any)
	if len(codes) != 1 {
		t.Fatalf("by_error_code = %#v, want the unclassified row", health["by_error_code"])
	}
	row, _ := codes[0].(map[string]any)
	if row["error_code"] != "unclassified" {
		t.Fatalf("error_code = %v, want unclassified", row["error_code"])
	}
}

// STREAMED AND BUFFERED MUST NOT BE AVERAGED TOGETHER.
//
// 0099's own header says so: a streamed duration is the whole stream, seconds
// where a buffered call is milliseconds, and one mean over both describes
// neither. It would also move whenever the mix moved rather than when the
// service did.
//
// The figures are chosen so a merged row would be arithmetically obvious: two
// buffered at 100/200 ms and two streamed at 5000/9000 ms. Merged, the mean is
// 3575; kept apart, 150 and 7000.
func TestHealthKeepsStreamedAndBufferedLatencyApart(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-time.Hour)
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 100, false)
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 200, false)
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 5000, true)
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 9000, true)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	models, ok := health["by_model"].([]any)
	if !ok || len(models) != 2 {
		t.Fatalf("by_model = %#v, want one row per response kind", health["by_model"])
	}

	byStreaming := map[bool]map[string]any{}
	for _, row := range models {
		entry, _ := row.(map[string]any)
		streaming, _ := entry["streaming"].(bool)
		byStreaming[streaming] = entry
	}
	buffered, streamed := byStreaming[false], byStreaming[true]
	if buffered == nil || streamed == nil {
		t.Fatalf("by_model does not carry both response kinds: %#v", models)
	}
	wantNumber(t, buffered, "avg_duration_ms", "150")
	wantNumber(t, streamed, "avg_duration_ms", "7000")
	// The merged mean, which must appear nowhere.
	for _, row := range []map[string]any{buffered, streamed} {
		if n, ok := row["avg_duration_ms"].(json.Number); ok && n.String() == "3575" {
			t.Fatalf("streamed and buffered were averaged together: %v", row)
		}
	}
}

// The p95 is reported as well as the mean, because the mean is what hides the
// tail. Nine fast requests and one slow one: the mean is dragged only slightly,
// the p95 lands in the tail.
func TestHealthReportsTheLatencyTailNotJustTheMean(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-time.Hour)
	for range 9 {
		plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 100, false)
	}
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 10_000, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)
	models, _ := health["by_model"].([]any)
	row, _ := models[0].(map[string]any)

	// mean = (9*100 + 10000) / 10 = 1090 — the slow request is nearly invisible.
	wantNumber(t, row, "avg_duration_ms", "1090")
	// p95 with percentile_cont over [100 x9, 10000] interpolates into the tail,
	// which is the number an operator investigating "chat feels slow" wants.
	p95, ok := row["p95_duration_ms"].(json.Number)
	if !ok {
		t.Fatalf("p95_duration_ms = %#v, want a number", row["p95_duration_ms"])
	}
	value, _ := p95.Float64()
	if value <= 1090 {
		t.Fatalf("p95 = %v, which is at or below the mean — the tail is not being reported", value)
	}
}

// A request that never resolved a model is real traffic and is counted in the
// totals, but it is not a model's health — a nameless row is not actionable.
// This is the one place the totals and the per-model rows disagree on purpose.
func TestHealthTotalsIncludeRequestsTheModelBreakdownCannot(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	at := usageNow.Add(-time.Hour)
	plantLatency(t, pool, usageProjectID, at, "gpt-4o", "openai", 100, false)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), at, "", "", 401, "unauthorized", 2, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	wantNumber(t, health, "requests", "2")
	wantNumber(t, health, "errors", "1")
	models, _ := health["by_model"].([]any)
	if len(models) != 1 {
		t.Fatalf("by_model = %#v, want only the resolved model", health["by_model"])
	}
	// And the unclassifiable request is still in the failure breakdown, which is
	// keyed by code rather than by model.
	codes, _ := health["by_error_code"].([]any)
	if len(codes) != 1 {
		t.Fatalf("by_error_code = %#v, want the unauthorized row", health["by_error_code"])
	}
}

// A project with no traffic has a health block with zero totals — a true
// statement, and a different one from "we could not look", which is what an
// absent block means.
func TestHealthIsPresentAndZeroForAnIdleProject(t *testing.T) {
	_, router := newUsageEnvironment(t)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	wantNumber(t, health, "requests", "0")
	wantNumber(t, health, "errors", "0")
	// Not NaN, and not absent: nothing failed.
	wantNumber(t, health, "error_rate", "0")
	for _, key := range []string{"by_error_code", "by_model", "daily"} {
		if _, ok := health[key].([]any); !ok {
			t.Errorf("health.%s = %#v, want an empty array", key, health[key])
		}
	}
}

// The trend chart's series, one point per UTC day that had traffic.
func TestHealthDailyTrendBucketsByUTCDay(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	day1 := time.Date(2026, 8, 18, 23, 30, 0, 0, time.UTC)
	day2 := time.Date(2026, 8, 19, 0, 30, 0, 0, time.UTC)
	plantLatency(t, pool, usageProjectID, day1, "gpt-4o", "openai", 100, false)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), day2, "gpt-4o", "openai", 500, "upstream_error", 50, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))
	health := healthBlock(t, body)

	daily, ok := health["daily"].([]any)
	if !ok || len(daily) != 2 {
		t.Fatalf("daily = %#v, want two UTC days (the rows are an hour apart across midnight)", health["daily"])
	}
	first, _ := daily[0].(map[string]any)
	second, _ := daily[1].(map[string]any)
	if first["date"] != "2026-08-18" || second["date"] != "2026-08-19" {
		t.Fatalf("daily buckets = %v / %v, want 2026-08-18 and 2026-08-19", first["date"], second["date"])
	}
	wantNumber(t, first, "errors", "0")
	wantNumber(t, second, "errors", "1")
}

// Both remaining caps must be VISIBLE, for the reason the users list's is: each
// sits beside an uncapped figure the client compares it against, so a silent
// cut produces two numbers on one screen that disagree with nothing saying why.
func TestTheRemainingCapsAreReported(t *testing.T) {
	pool, router := newUsageEnvironment(t)

	plantRequest(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 1, 1)
	plantFailure(t, pool, usageProjectID, objectids.UserIDFromTestNumber(7), usageNow.Add(-time.Hour), "gpt-4o", "openai", 500, "upstream_error", 5, false)

	_, body := usageGet(t, router, fmt.Sprintf("/analytics/prompt_lib/%s", usageProjectID))

	// Present and false, not absent: an absent flag reads as false and cannot be
	// told apart from a server that does not send one.
	if truncated, ok := body["models_truncated"].(bool); !ok || truncated {
		t.Fatalf("models_truncated = %#v, want false for a one-model project", body["models_truncated"])
	}
	health := healthBlock(t, body)
	if truncated, ok := health["error_codes_truncated"].(bool); !ok || truncated {
		t.Fatalf("error_codes_truncated = %#v, want false for a one-code project", health["error_codes_truncated"])
	}
}
