package gateway_test

// Paging of the admin gateway lists against the REAL schema: a catalogue of
// more than 200 rows reachable page by page, the filtered total, the filters,
// and the usage breakdowns paged on their own.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
)

// withPriceOverride applies shared migration 0097, the override columns the
// catalogue reads; the gateway corpus newAlertPool applies stops before it.
func withPriceOverride(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	sql, err := os.ReadFile("../../../migrations/shared/0097_gateway_model_price_override.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(sql)); err != nil {
		t.Fatalf("apply 0097: %v", err)
	}
}

func pagingHandler(pool *pgxpool.Pool) http.Handler {
	return gateway.NewLLMProxyHandler(pool, nil).Routes(gateway.LLMProxyGates{
		Usage: admitAll, CatalogueView: admitAll, CatalogueManage: admitAll,
	})
}

func pagingGet(t *testing.T, h http.Handler, target string) map[string]any {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, rr.Code, rr.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rr.Body, err)
	}
	if reason, bad := body["error"]; bad {
		t.Fatalf("GET %s answered an explained empty page: %v", target, reason)
	}
	return body
}

func pagingNames(body map[string]any) []string {
	var out []string
	for _, raw := range body["items"].([]any) {
		row := raw.(map[string]any)
		out = append(out, row["provider"].(string)+"/"+row["model_name"].(string))
	}
	return out
}

// 3 providers x 100 models = 300 catalogue rows, past the old 200-row cap.
func TestCatalogueOfMoreThanTwoHundredRowsIsReachableByPaging(t *testing.T) {
	pool := newAlertPool(t)
	withPriceOverride(t, pool)
	ctx := t.Context()
	providers := []string{"azure", "openai", "zeta"}
	for _, provider := range providers {
		for i := 0; i < 100; i++ {
			if _, err := pool.Exec(ctx, `
INSERT INTO gateway.gateway_models (provider, model_name, input_cost_per_1m_tokens, output_cost_per_1m_tokens)
VALUES ($1, $2, $3, $3)`, provider, fmt.Sprintf("m-%03d", i), 1.0); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
	}
	// One unpriced row (no price at all), one overridden, one called in the window.
	must := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	must(`INSERT INTO gateway.gateway_models (provider, model_name) VALUES ('openai', 'no-price')`)
	must(`UPDATE gateway.gateway_models SET price_overridden = true, price_overridden_at = now() WHERE provider = 'zeta' AND model_name = 'm-007'`)
	must(`
INSERT INTO gateway.llm_usage_events (event_id, project_id, user_id, provider, model, cost_usd, period_start, period_end, occurred_at, api_requests)
VALUES (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', 'azure', 'm-042', 0.5, date_trunc('month', now()), date_trunc('month', now()) + interval '1 month', now(), 3)`)
	h := pagingHandler(pool)

	// Walk the whole catalogue 100 rows at a time: every row once, in order.
	seen := []string{}
	for offset := 0; ; offset += 100 {
		body := pagingGet(t, h, fmt.Sprintf("/models?window=7d&limit=100&offset=%d", offset))
		if body["total"] != float64(301) {
			t.Fatalf("total = %v, want 301", body["total"])
		}
		if body["truncated"] != false {
			t.Fatalf("a paged response reported truncated at offset %d", offset)
		}
		names := pagingNames(body)
		if len(names) == 0 {
			break
		}
		seen = append(seen, names...)
	}
	if len(seen) != 301 {
		t.Fatalf("paging reached %d rows, want 301", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i-1] >= seen[i] {
			t.Fatalf("not ordered by provider, model at %d: %q then %q", i, seen[i-1], seen[i])
		}
	}

	// Past the end: no rows, but the total is still the filtered count.
	if body := pagingGet(t, h, "/models?limit=50&offset=5000"); len(pagingNames(body)) != 0 || body["total"] != float64(301) {
		t.Fatalf("past the end: %v", body)
	}

	// The default page is 50 and an unpaged caller is told rows were left out.
	body := pagingGet(t, h, "/models")
	if len(pagingNames(body)) != 50 || body["truncated"] != true || body["total"] != float64(301) {
		t.Fatalf("default page: %d rows, truncated %v, total %v", len(pagingNames(body)), body["truncated"], body["total"])
	}
	// A limit above 200 is clamped.
	if body := pagingGet(t, h, "/models?limit=100000"); len(pagingNames(body)) != 200 {
		t.Fatalf("clamp: %d rows", len(pagingNames(body)))
	}
	// The providers are every provider, whatever the filter.
	if got := fmt.Sprint(pagingGet(t, h, "/models?provider=zeta&limit=5")["providers"]); got != "[azure openai zeta]" {
		t.Fatalf("providers = %s", got)
	}

	for name, c := range map[string]struct {
		query string
		total float64
		first string
	}{
		"provider":   {"provider=zeta", 100, "zeta/m-000"},
		"search":     {"q=m-04", 30, "azure/m-040"},
		"used":       {"used_only=true", 1, "azure/m-042"},
		"overridden": {"overridden_only=true", 1, "zeta/m-007"},
		"unpriced":   {"unpriced_only=true", 1, "openai/no-price"},
		"combined":   {"provider=azure&used_only=true", 1, "azure/m-042"},
		"none":       {"provider=azure&overridden_only=true", 0, ""},
	} {
		values, _ := url.ParseQuery(c.query)
		values.Set("window", "7d")
		body := pagingGet(t, h, "/models?"+values.Encode())
		names := pagingNames(body)
		if body["total"] != c.total {
			t.Errorf("%s: total = %v, want %v", name, body["total"], c.total)
		}
		if c.first != "" && (len(names) == 0 || names[0] != c.first) {
			t.Errorf("%s: first = %v, want %s", name, names, c.first)
		}
	}
}

// The hidden project of the admin assistant is no project of the deployment
// (ADR-0064 section 4): its spend is in no row of the projects breakdown and
// in no count of its pager, so a pager does not walk past the last row.
func TestUsageProjectsPagerDoesNotCountTheHiddenProject(t *testing.T) {
	pool := newAlertPool(t)
	ctx := t.Context()
	now := time.Now()
	hidden := objectids.ProjectIDFromTestNumber(900)
	for _, statement := range []string{
		`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
		 SELECT $1, 'hidden-assistant-project', id, '{}', true FROM public.auth_core__user ORDER BY id LIMIT 1`,
		`INSERT INTO elitea_auth.admin_assistant_project (project_guid, ready_at) VALUES ($1, now())`,
	} {
		if _, err := pool.Exec(ctx, statement, hidden); err != nil {
			t.Fatalf("seed the hidden project: %v", err)
		}
	}
	for i, project := range []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2), hidden} {
		if _, err := pool.Exec(ctx, `
INSERT INTO gateway.llm_usage_events (event_id, project_id, user_id, provider, model, cost_usd, period_start, period_end, occurred_at, api_requests)
VALUES (gen_random_uuid(), $1, $2, 'p', $3, 1, date_trunc('month', $4::timestamptz), date_trunc('month', $4::timestamptz) + interval '1 month', $4, 1)`,
			project, objectids.UserIDFromTestNumber(1), fmt.Sprintf("model-%d", i), now); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	body := pagingGet(t, pagingHandler(pool), "/usage?window=7d")
	if rows := len(body["projects"].([]any)); rows != 2 || body["projects_total"] != float64(2) {
		t.Fatalf("projects breakdown: %d rows, total %v, want 2 and 2", rows, body["projects_total"])
	}
}

// Each usage breakdown pages on its own and carries its own total.
func TestUsageBreakdownsPageIndependently(t *testing.T) {
	pool := newAlertPool(t)
	ctx := t.Context()
	now := time.Now()
	// 60 models, 40 projects, 30 members; every event costs a distinct amount
	// except for ties, which the tie-break must still order totally.
	for i := 0; i < 60; i++ {
		if _, err := pool.Exec(ctx, `
INSERT INTO gateway.llm_usage_events (event_id, project_id, user_id, provider, model, cost_usd, period_start, period_end, occurred_at, api_requests)
VALUES (gen_random_uuid(), $1, $2, 'p', $3, 1, date_trunc('month', $4::timestamptz), date_trunc('month', $4::timestamptz) + interval '1 month', $4, 1)`,
			objectids.ProjectIDFromTestNumber(uint64(i%40+1)), objectids.UserIDFromTestNumber(uint64(i%30+1)), fmt.Sprintf("model-%02d", i), now); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	h := pagingHandler(pool)
	read := func(target string) map[string]any { return pagingGet(t, h, target) }

	body := read("/usage?window=7d&models_limit=25&models_offset=50&projects_limit=10")
	if len(body["models"].([]any)) != 10 || body["models_total"] != float64(60) {
		t.Fatalf("models page: %d rows, total %v", len(body["models"].([]any)), body["models_total"])
	}
	if len(body["projects"].([]any)) != 10 || body["projects_total"] != float64(40) {
		t.Fatalf("projects page: %d rows, total %v", len(body["projects"].([]any)), body["projects_total"])
	}
	if len(body["members"].([]any)) != 25 || body["members_total"] != float64(30) {
		t.Fatalf("members default page: %d rows, total %v", len(body["members"].([]any)), body["members_total"])
	}
	// The members request named no paging and 5 rows were left out: truncated.
	if body["members_truncated"] != true || body["models_truncated"] != false {
		t.Fatalf("truncated: members %v, models %v", body["members_truncated"], body["models_truncated"])
	}

	// Every model once, in order, across pages.
	seen := map[string]bool{}
	for offset := 0; offset < 60; offset += 25 {
		page := read(fmt.Sprintf("/usage?window=7d&models_limit=25&models_offset=%d", offset))
		for _, raw := range page["models"].([]any) {
			key := raw.(map[string]any)["key"].(string)
			if seen[key] {
				t.Fatalf("%s repeated across pages", key)
			}
			seen[key] = true
		}
	}
	if len(seen) != 60 {
		t.Fatalf("paging reached %d models, want 60", len(seen))
	}
}

// The request log pages by limit and offset beside its cursor, and answers the
// size of the filtered window.
func TestRequestLogPagesByOffsetAndAnswersTheTotal(t *testing.T) {
	pool := newAlertPool(t)
	for i := 0; i < 30; i++ {
		status := 200
		if i%10 == 0 {
			status = 500
		}
		if _, err := pool.Exec(t.Context(), `
INSERT INTO gateway.llm_request_logs (occurred_at, project_id, user_id, route, method, status, duration_ms, provider, model)
VALUES (now(), '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '/llm/v1/chat', 'POST', $1, 10, 'p', 'm')`, status); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	h := pagingHandler(pool)
	body := pagingGet(t, h, "/logs?window=7d&limit=10&offset=20")
	if len(body["items"].([]any)) != 10 || body["total"] != float64(30) || body["offset"] != float64(20) {
		t.Fatalf("page 3: %d rows, total %v, offset %v", len(body["items"].([]any)), body["total"], body["offset"])
	}
	if failed := pagingGet(t, h, "/logs?window=7d&failed=true&limit=2"); failed["total"] != float64(3) {
		t.Fatalf("filtered total = %v, want 3", failed["total"])
	}
	// The newest row is first, also when the ids have different lengths, and the
	// client's session label is on its row ("" on a row without one, #4298).
	if _, err := pool.Exec(t.Context(), `
UPDATE gateway.llm_request_logs SET client_session = 'pi-session-1' WHERE id = (SELECT max(id) FROM gateway.llm_request_logs)`); err != nil {
		t.Fatal(err)
	}
	newest := pagingGet(t, h, "/logs?window=7d&limit=2")["items"].([]any)
	if first, second := newest[0].(map[string]any)["client_session"], newest[1].(map[string]any)["client_session"]; first != "pi-session-1" || second != "" {
		t.Fatalf("client_session = %v and %v, want the label and an empty one", first, second)
	}
	// Past the 200 maximum the page is clamped.
	if clamped := pagingGet(t, h, "/logs?window=7d&limit=100000"); clamped["limit"] != float64(200) {
		t.Fatalf("limit = %v, want 200", clamped["limit"])
	}
}
