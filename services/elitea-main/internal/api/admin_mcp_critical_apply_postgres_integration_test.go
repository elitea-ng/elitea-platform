package api

// The apply of a critical plan from its client, through the finished router
// over PostgreSQL (ADR-0064 section 5; issue 3837 and its review): the step of
// plan_add_llm_provider calls the console's own critical route in this process,
// as the person whose client holds the grant, and the route's own gates must let
// it through only with the approval that this call consumed.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func (j *journey) criticalInClient(on bool) {
	j.t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	j.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyCriticalInClient)
	j.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`, agenticadmin.Section, agenticadmin.KeyCriticalInClient, value)
	j.settle()
}

// approve records the approval the page records once the person signed in again:
// for the plan as the page shows it, the person, the client and its grant.
func (j *journey) approve(planID string) {
	j.t.Helper()
	digest := j.digestOf(planID)
	j.exec(`INSERT INTO elitea_auth.plan_approvals
		(id, plan_id, person_id, client_id, token_id, session_digest, plan_digest, flow_id, reason_code, reason,
		 requested_at, authenticated_at, expires_at)
		SELECT gen_random_uuid(), id, person_id::uuid, client_id, token_id, repeat('a', 64), $2, gen_random_uuid(),
		       'maintenance', 'a journey of the end to end tests',
		       now() - interval '3 seconds', now() - interval '2 seconds', now() - interval '2 seconds' + interval '5 minutes'
		  FROM elitea_auth.admin_plans WHERE id = $1`, planID, digest)
}

const addProviderArguments = `{"name":"critical vllm","provider_type":"vllm","api_base":"https://llm.example.org/v1",` +
	`"models":[{"title":"critical-chat","name":"qwen-27b","input_price_per_1m_tokens":0.5,"output_price_per_1m_tokens":1.5}]}`

// criticalPlan makes the plan of a provider and fills the slot of its key.
func (j *journey) criticalPlan() string {
	j.t.Helper()
	planID, made := j.plan("plan_add_llm_provider", addProviderArguments)
	if made["level"] != "critical" || made["state"] != "pending_slots" {
		j.t.Fatalf("%v", made)
	}
	if status, page := j.console(http.MethodPut, "/api/v2/console/plans/"+planID+"/slots/0", map[string]string{"secret": e2eSecretKey}, true); status/100 != 2 {
		j.t.Fatalf("the slot: %d %v", status, page)
	}
	return planID
}

func TestAnApprovedProviderPlanIsAppliedByItsClientThroughTheConsoleRoutes(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	planID := j.criticalPlan()
	j.approve(planID)
	applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("apply: http %d %+v receipts %v", status, applied, j.receipts(planID))
	}
	facts := newPlanFacts(j.pool)
	provider, found, err := facts.ProviderOf(t.Context(), "critical vllm")
	if err != nil || !found || provider.Type != "vllm" {
		t.Fatalf("the provider: %+v %v %v", provider, found, err)
	}
	schema, _ := facts.schema()
	if j.text(`SELECT count(*)::text FROM `+schema+`.configuration WHERE elitea_title = 'critical-chat' AND shared = true`) != "1" {
		t.Fatal("the model was not written")
	}
	price, err := facts.ModelPrice(t.Context(), "vllm", "qwen-27b")
	if err != nil || !price.Found || !strings.HasPrefix(price.Columns[0], "0.5") || !strings.HasPrefix(price.Columns[1], "1.5") {
		t.Fatalf("the price: %+v %v", price, err)
	}
	if got := j.text(`SELECT count(*)::text FROM elitea_auth.plan_approvals WHERE plan_id = $1 AND consumed_at IS NOT NULL`, planID); got != "1" {
		t.Fatalf("the approval was consumed %s times", got)
	}
	j.assertNoSecretInTheRecords(e2eSecretKey)
}

// consumed is the proof of a consume of the approval of the plan, as the lease
// transaction makes it, and the principal of the client that holds the grant.
func (j *journey) consumed(planID string) (*approvals.Consumed, auth.User) {
	j.t.Helper()
	j.approve(planID)
	var binding approvals.Binding
	binding.PlanID = planID
	var person objectids.UserID
	if err := j.pool.QueryRow(j.t.Context(), `SELECT person_id::uuid, client_id, token_id FROM elitea_auth.admin_plans WHERE id = $1`, planID).
		Scan(&person, &binding.ClientID, &binding.TokenID); err != nil {
		j.t.Fatal(err)
	}
	binding.PersonID, binding.PlanDigest = person, j.digestOf(planID)
	proof, err := approvals.Consume(j.t.Context(), j.pool, binding)
	if err != nil {
		j.t.Fatalf("consume: %v", err)
	}
	user, err := steprunner.Person{
		UserID: person, Email: "agent-admin@autotest.local", Kind: auth.CredentialKindMCP, TokenID: binding.TokenID, ClientID: binding.ClientID,
		Scopes: j.scopes(),
	}.User()
	if err != nil {
		j.t.Fatal(err)
	}
	return proof, user
}

func (j *journey) scopes() []string {
	var scopes []string
	for _, permission := range permissionsOfDecls() {
		row, _ := adminaccess.Lookup(permission)
		scopes = append(scopes, adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	}
	return scopes
}

// callRoute is the step's call of a console route through the route caller.
func (j *journey) callRoute(ctx context.Context, user auth.User, method, route string, body string) (int, string) {
	j.t.Helper()
	reply, err := newRouterCaller(j.router).Call(ctx, adminmcp.RouteCall{
		User: user, Method: method, Route: route, Body: []byte(body),
		Reason: adminaccess.ReasonInput{Code: "other", Text: "an end to end test"},
	})
	if err != nil {
		j.t.Fatalf("%s %s: %v", method, route, err)
	}
	return reply.Status, string(reply.Body)
}

const providerBody = `{"elitea_title":"approved vllm","type":"vllm","data":{"api_base":"https://llm.example.org/v1"}}`

func TestTheRouteOpensACriticalEntryOnlyForTheApprovalOfItsOwnStep(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	planID := j.criticalPlan()
	proof, user := j.consumed(planID)
	const provider = "/api/v2/console/gateway/providers"
	refused := func(status int, body string) bool {
		return status == http.StatusForbidden && strings.Contains(body, adminaccess.CodeTokenCriticalAction)
	}
	// No approval on the call: the same call is refused by the route.
	if status, body := j.callRoute(t.Context(), user, http.MethodPost, provider, providerBody); !refused(status, body) {
		t.Fatalf("a critical route served an mcp person without the approval: %d %s", status, body)
	}
	// The approval of another method, or of another route: refused.
	for _, other := range []struct{ method, pattern string }{
		{http.MethodPut, provider},
		{http.MethodPost, "/api/v2/console/gateway/model-prices"},
		{http.MethodPost, "/api/v2/console/gateway/providers/{configID}/check"},
	} {
		ctx := auth.ContextWithInProcessApproval(t.Context(), proof, other.method, other.pattern)
		if status, body := j.callRoute(ctx, user, http.MethodPost, provider, providerBody); !refused(status, body) {
			t.Errorf("the approval of %s %s opened %s: %d %s", other.method, other.pattern, provider, status, body)
		}
	}
	// A value made without a proof is no value.
	var none *approvals.Consumed
	if status, body := j.callRoute(auth.ContextWithInProcessApproval(t.Context(), none, http.MethodPost, provider), user, http.MethodPost, provider, providerBody); !refused(status, body) {
		t.Errorf("a missing proof opened the route: %d %s", status, body)
	}
	if status, body := j.callRoute(auth.ContextWithInProcessApproval(t.Context(), &approvals.Consumed{}, http.MethodPost, provider), user, http.MethodPost, provider, providerBody); !refused(status, body) {
		t.Errorf("a zero proof opened the route: %d %s", status, body)
	}
	if j.pendingProviders() != 0 {
		t.Fatal("a refused call wrote a provider")
	}
	// The approval of the same method and route for an entry of another name opens
	// nothing: the approval is bound to the entries its step was admitted for.
	if status, body := j.callRoute(auth.ContextWithInProcessApproval(t.Context(), proof, http.MethodPost, provider, "another_entry"), user, http.MethodPost, provider, providerBody); !refused(status, body) {
		t.Errorf("the approval of an entry of another name opened the route: %d %s", status, body)
	}
	if j.pendingProviders() != 0 {
		t.Fatal("a refused call wrote a provider")
	}
	// The approval of this very step opens it; the entry of this route has no name.
	ctx := auth.ContextWithInProcessApproval(t.Context(), proof, http.MethodPost, provider, "")
	if status, body := j.callRoute(ctx, user, http.MethodPost, provider, providerBody); status/100 != 2 {
		t.Fatalf("the approval of the step did not open its route: %d %s", status, body)
	}
}

func (j *journey) pendingProviders() int {
	j.t.Helper()
	schema, _ := newPlanFacts(j.pool).schema()
	var n int
	if err := j.pool.QueryRow(j.t.Context(), `SELECT count(*) FROM `+schema+`.configuration WHERE elitea_title = 'approved vllm'`).Scan(&n); err != nil {
		j.t.Fatal(err)
	}
	return n
}

// An entry marked console only is never opened, with the approval of its own
// method and pattern or without it.
func TestTheApprovalNeverOpensAConsoleOnlyEntry(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	proof, user := j.consumed(j.criticalPlan())
	const pattern = "/api/v2/console/permissions/{scope}/{mode}"
	found := false
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Method == http.MethodPut && entry.Pattern == pattern && entry.ConsoleOnly {
			found = true
		}
	}
	if !found {
		t.Fatalf("%s is not a console only entry any more: pick another", pattern)
	}
	for _, ctx := range []context.Context{
		auth.ContextWithInProcessApproval(t.Context(), proof, http.MethodPut, pattern),
		t.Context(),
	} {
		request := httptest.NewRequestWithContext(auth.ContextWithInProcessPrincipal(ctx, user), http.MethodPut, "/api/v2/console/permissions/x/y", strings.NewReader(`{}`))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		j.router.ServeHTTP(recorder, request)
		// Some earlier gate of the route may answer first (the permission of a
		// person with no console role); either way the call is refused, and the
		// rule that never opens the entry is held by adminaccess.ConsoleOnlyRefusal.
		if recorder.Code != http.StatusForbidden {
			t.Errorf("a console only entry was not refused: %d %s", recorder.Code, recorder.Body.String())
		}
	}
}

// The value is made by the process: a request that arrives on the network, with
// the token of the client and any header, finds the route closed.
func TestANetworkRequestCannotCarryTheApproval(t *testing.T) {
	j := newJourney(t)
	for _, header := range []string{"X-Elitea-Plan-Approval", "X-Elitea-In-Process-Approval", "X-Elitea-Approval-Consumed"} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2/console/gateway/providers", strings.NewReader(providerBody))
		request.Header.Set("Authorization", "Bearer "+j.token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(header, "true")
		recorder := httptest.NewRecorder()
		j.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s: a network request of the client reached a critical route: %d %s", header, recorder.Code, recorder.Body.String())
		}
	}
	if j.pendingProviders() != 0 {
		t.Fatal("a provider was written")
	}
}

// The setting is asked at the consume: with it off, an approval that was recorded
// opens nothing, and the plan is not applied by the client.
func TestAnApprovalOpensNothingWhileCriticalInClientIsOff(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	planID := j.criticalPlan()
	j.approve(planID)
	j.criticalInClient(false)
	applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied != nil && applied.StructuredContent["state"] == "applied" {
		t.Fatalf("applied with the setting off: http %d %+v", status, applied)
	}
	if j.pendingProviders() != 0 || j.text(`SELECT count(*)::text FROM elitea_auth.plan_approvals WHERE plan_id = $1 AND consumed_at IS NOT NULL`, planID) != "0" {
		t.Fatal("the setting off still consumed the approval or wrote a provider")
	}
}

// The save of an identity provider is one route with three entries, and what a
// request is depends on the stored provider. The handler applies the rule to the
// entry it classified: a step of an mcp person changes the name, and a change of
// trust or turning the provider off is refused, with an approval of this very
// route too, because those entries are console only.
func TestTheHandlerDecidesForAStepOnARouteWithSeveralEntries(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	const pattern = "/api/v2/console/identity_providers/console/{key}"
	const path = "/api/v2/console/identity_providers/console/route_sso"
	save := func(name, issuer string, enabled bool) map[string]any {
		return map[string]any{"kind": "oidc", "display_name": name, "enabled": enabled,
			"oidc": map[string]any{"issuer": issuer, "client_id": "route-client", "redirect_uri": "https://app.example.org/callback"}}
	}
	const issuer = "https://login.example.org"
	if status, code := j.restAs(auth.CredentialKindSession, true, http.MethodPut, path, save("Route", issuer, true)); status/100 != 2 {
		t.Fatalf("the provider was not created: %d %s", status, code)
	}
	proof, user := j.consumed(j.criticalPlan())
	stored := func() string {
		return j.text(`SELECT display_name || '|' || enabled::text || '|' || (config::jsonb->>'issuer') FROM elitea_auth.identity_providers WHERE provider_key = 'route_sso'`)
	}
	call := func(ctx context.Context, body map[string]any) (int, string) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := newRouterCaller(j.router).Call(ctx, adminmcp.RouteCall{
			User: user, Method: http.MethodPut, Route: pattern, Path: map[string]string{"key": "route_sso"}, Body: raw,
			Reason: adminaccess.ReasonInput{Code: "other", Text: "an end to end test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return reply.Status, string(reply.Body)
	}
	approved := auth.ContextWithInProcessApproval(t.Context(), proof, http.MethodPut, pattern)
	for name, body := range map[string]map[string]any{
		"trust":   save("Route", "https://login2.example.org", true),
		"disable": save("Route", issuer, false),
	} {
		for how, ctx := range map[string]context.Context{"without": t.Context(), "with": approved} {
			if status, answer := call(ctx, body); status != http.StatusForbidden || !strings.Contains(answer, adminaccess.CodeTokenCriticalAction) {
				t.Errorf("%s %s an approval: %d %s", name, how, status, answer)
			}
		}
	}
	if got := stored(); got != "Route|true|"+issuer {
		t.Fatalf("a refused step changed the provider: %s", got)
	}
	if status, answer := call(t.Context(), save("Route renamed", issuer, true)); status/100 != 2 {
		t.Fatalf("a change of the name: %d %s", status, answer)
	}
	if got := stored(); got != "Route renamed|true|"+issuer {
		t.Fatalf("after the change of the name: %s", got)
	}
}
