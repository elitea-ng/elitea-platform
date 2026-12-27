package api

// One journey for each of the three plan tools, from the plan through the
// person's confirmation to the applied steps, through the finished router over
// PostgreSQL (ADR-0064 decision 3; issues 3825 to 3827, and the review of them):
// the real step kinds call the real console routes as the person, and the rows
// those routes write are read back.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// memoryDefaults is the vault side of the platform default model, in memory: the
// eligibility rule that decides what can be the default is the real one, which
// reads the rows the routes wrote.
type memoryDefaults struct {
	mu   sync.Mutex
	name string
}

func (m *memoryDefaults) LoadPlatformModelDefault(_ context.Context, project objectids.ProjectID, _ configurationapp.CurrentModelSection) (configurationapp.CurrentModelDefault, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.name == "" {
		return configurationapp.CurrentModelDefault{}, nil
	}
	return configurationapp.CurrentModelDefault{Name: m.name, ProjectID: project.String()}, nil
}

func (m *memoryDefaults) LoadProjectModelDefault(context.Context, objectids.ProjectID, string) (configurationapp.CurrentModelDefault, error) {
	return configurationapp.CurrentModelDefault{}, nil
}

func (m *memoryDefaults) SetCurrentModelDefault(_ context.Context, selection configurationapp.CurrentModelDefaultSelection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.name = selection.Name
	return nil
}

func (m *memoryDefaults) ClearCurrentModelDefault(context.Context, configurationapp.CurrentModelDefaultClear) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	had := m.name != ""
	m.name = ""
	return had, nil
}

func (m *memoryDefaults) current() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.name
}

type journey struct {
	*adminMCPFixture
	token    string
	defaults *memoryDefaults
}

func newJourney(t *testing.T, extra ...func(*RouterConfig)) *journey {
	t.Helper()
	t.Setenv("ELITEA_AI_PROJECT_ID", objectids.ProjectIDFromTestNumber(2).String())
	ring, err := vaultkey.New("v1", map[string][]byte{"v1": []byte(base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))})
	if err != nil {
		t.Fatal(err)
	}
	vault, err := slots.New(ring)
	if err != nil {
		t.Fatal(err)
	}
	defaults := &memoryDefaults{}
	f := newAdminMCPFixture(t, func(cfg *RouterConfig) {
		cfg.PlanSlots = vault
		candidates, err := dbrepos.NewCurrentModelsRepository(cfg.Pool)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := dbrepos.NewPlatformModelDefaultRowsRepository(cfg.Pool)
		if err != nil {
			t.Fatal(err)
		}
		service, err := configurationapp.NewPlatformModelDefaultService(candidates, defaults, defaults, rows, rows, nil, objectids.ProjectIDFromTestNumber(2))
		if err != nil {
			t.Fatal(err)
		}
		cfg.PlatformModelDefaults = service
		for _, option := range extra {
			option(cfg)
		}
	})
	f.enableWrites()
	f.grant(f.person, "journey-manager", permissionsOfDecls()...)
	f.allowPersonalDataForExternalClients(true)
	token, _ := f.session(adminMCPSession{resource: adminMCPResource, person: f.person, scopes: append(journeyScopes(), adminaccess.AgentScopePersonalData)})
	return &journey{adminMCPFixture: f, token: token, defaults: defaults}
}

// journeyScopes are the read and write scopes of every area a plan tool reaches,
// without the personal data scope.
func journeyScopes() []string {
	var scopes []string
	for _, permission := range permissionsOfDecls() {
		row, _ := adminaccess.Lookup(permission)
		scopes = append(scopes, adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	}
	return scopes
}

// tokenWithoutPersonalData is a second client of the person that holds every
// scope of the journey but the personal data scope.
func (j *journey) tokenWithoutPersonalData() string {
	j.t.Helper()
	token, _ := j.session(adminMCPSession{resource: adminMCPResource, person: j.person, scopes: journeyScopes()})
	return token
}

// plan calls a plan tool as the client and answers the plan id.
func (j *journey) plan(tool, arguments string) (string, map[string]any) {
	j.t.Helper()
	answer, status := j.callTool(j.token, tool, arguments)
	if answer == nil || answer.IsError {
		j.t.Fatalf("%s: http %d %+v", tool, status, answer)
	}
	id, _ := answer.StructuredContent["plan_id"].(string)
	if !strings.HasPrefix(id, "pl_") {
		j.t.Fatalf("%s made no plan: %+v", tool, answer.StructuredContent)
	}
	return id, answer.StructuredContent
}

// console is a request of the person's browser session to the plan pages: a
// server-side session of the person, the sign-in recent or not.
func (j *journey) console(method, path string, body any, recent bool) (int, map[string]any) {
	j.t.Helper()
	return j.consoleReason(method, path, body, recent, true)
}

// consoleReason is console, with the reason of the request sent or left out.
func (j *journey) consoleReason(method, path string, body any, recent, withReason bool) (int, map[string]any) {
	j.t.Helper()
	user, err := steprunner.Person{
		UserID: j.person, Email: "agent-admin@autotest.local", Kind: auth.CredentialKindSession, BrowserSessionRef: 1,
	}.User()
	if err != nil {
		j.t.Fatal(err)
	}
	ctx := auth.ContextWithInProcessPrincipal(j.t.Context(), user)
	if recent {
		ctx = auth.ContextWithInProcessSignIn(ctx)
	}
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	request := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if withReason {
		request.Header.Set(adminaccess.ReasonCodeHeader, "other")
		request.Header.Set(adminaccess.ReasonHeader, url.PathEscape("a journey of the end to end tests"))
	}
	recorder := httptest.NewRecorder()
	j.router.ServeHTTP(recorder, request)
	var out map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &out)
	if out == nil {
		out = map[string]any{"raw": recorder.Body.String()}
	}
	return recorder.Code, out
}

func (j *journey) digestOf(planID string) string {
	digest, _ := j.pageOf(planID)
	return digest
}

// pageOf is the digest and the target of the plan's page.
func (j *journey) pageOf(planID string) (string, string) {
	j.t.Helper()
	status, page := j.console(http.MethodGet, "/api/v2/console/plans/"+planID, nil, true)
	if status != http.StatusOK {
		j.t.Fatalf("the plan page: %d %v", status, page)
	}
	digest, _ := page["digest"].(string)
	target, _ := page["target"].(string)
	if digest == "" {
		j.t.Fatalf("the plan page has no digest: %v", page)
	}
	return digest, target
}

// needsThePerson is the answer of apply_plan to a plan the person has not
// confirmed: the plan stays unapplied and says what the page is for.
func needsThePerson(body string) bool {
	return strings.Contains(body, "Open the page of this plan") || strings.Contains(body, "confirmation_required")
}

// confirmAndApply is the client's apply of an access plan: refused until the
// person confirms on the page, then applied.
func (j *journey) confirmAndApply(planID string) map[string]any {
	j.t.Helper()
	response := j.do(adminMCPRequest{token: j.token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"apply_plan","arguments":{"plan_id":"` + planID + `"}}}`})
	if !needsThePerson(response.Body.String()) {
		j.t.Fatalf("a plan that grants access was applied without the person: http %d %s", response.Code, response.Body.String())
	}
	digest, target := j.pageOf(planID)
	status, page := j.console(http.MethodPost, "/api/v2/console/plans/"+planID+"/confirm", map[string]string{"digest": digest, "typed_name": target}, true)
	if status/100 != 2 {
		j.t.Fatalf("confirm: %d %v", status, page)
	}
	applied, httpStatus := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		j.t.Fatalf("apply: http %d %+v receipts %v", httpStatus, applied, j.receipts(planID))
	}
	return applied.StructuredContent
}

func (j *journey) receipts(planID string) map[int]string {
	j.t.Helper()
	rows, err := j.pool.Query(j.t.Context(), `SELECT step_index, status || '|' || created_id || '|' || error_code FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1`, planID)
	if err != nil {
		j.t.Fatal(err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var index int
		var text string
		if err := rows.Scan(&index, &text); err != nil {
			j.t.Fatal(err)
		}
		out[index] = text
	}
	return out
}

// assertNoSecretInTheRecords scans the audit rows and every table of the plans
// for a value that must never be written there.
func (j *journey) assertNoSecretInTheRecords(secret string) {
	j.t.Helper()
	// A control: the scan sees what is there.
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans AS r WHERE r::text LIKE '%' || 'pl_' || '%'`) == "0" {
		j.t.Fatal("the scan finds no plan row at all")
	}
	for _, table := range []string{
		"centry.audit_events", "elitea_auth.admin_plans", "elitea_auth.admin_plan_payloads", "elitea_auth.admin_plan_receipts",
		"elitea_auth.admin_plan_confirmations", "elitea_auth.admin_plan_slots", "elitea_auth.admin_plan_slot_events",
	} {
		if got := j.text(`SELECT count(*)::text FROM `+table+` AS r WHERE r::text LIKE '%' || $1 || '%'`, secret); got != "0" {
			j.t.Errorf("%s holds the value in %s rows", table, got)
		}
	}
}

func (j *journey) centralRole() string {
	j.t.Helper()
	roles, err := newPlanFacts(j.pool).Roles(j.t.Context(), objectids.ProjectID{})
	if err != nil {
		j.t.Fatal(err)
	}
	if len(roles) == 0 {
		j.t.Fatal("no central roles")
	}
	return j.text(`SELECT name FROM public.auth_core__role WHERE mode = 'default' AND name NOT IN ('admin', 'system') ORDER BY name LIMIT 1`)
}

func TestJourneyOnboardATeamFromPlanThroughConfirmationToTheRows(t *testing.T) {
	j := newJourney(t)
	role := j.centralRole()
	planID, made := j.plan("plan_onboard_team", `{"project_name":"journey team","monthly_limit":250,"members":[{"email":"journey.ann@example.org","role":"`+role+`"}]}`)
	if made["level"] != "access" {
		t.Fatalf("%v", made)
	}
	if j.text(`SELECT count(*)::text FROM centry.project WHERE name = 'journey team'`) != "0" {
		t.Fatal("planning created the project")
	}
	j.confirmAndApply(planID)
	project := j.text(`SELECT id::text FROM centry.project WHERE name = 'journey team'`)
	if got := j.text(`SELECT count(*)::text FROM public.auth_core__project_user_role AS m JOIN public.auth_core__user AS u ON u.id = m.user_id
		WHERE m.project_id = $1 AND lower(u.email) = 'journey.ann@example.org'`, project); got != "1" {
		t.Fatalf("the member is not in the project: %s", got)
	}
	if got := j.text(`SELECT count(*)::text FROM gateway.project_budget WHERE project_id = $1 AND hard_limit_usd = 250`, project); got != "1" {
		t.Fatalf("the budget is not set: %s", got)
	}
	// The steps after the project took its id from the receipt.
	receipts := j.receipts(planID)
	if receipts[0] != "committed|project:"+project+"|" {
		t.Fatalf("receipts %v", receipts)
	}
}

func TestJourneyToolkitAccessFromPlanThroughConfirmationToTheRows(t *testing.T) {
	j := newJourney(t)
	project := objectids.ProjectIDFromTestNumber(7411)
	j.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ($1, 'journey access', $2, '{}', true)`, project, j.person)
	j.exec(`INSERT INTO centry.connector_requests (project_id, target_kind, target, toolkit_type, platform_wide, project_ids, egress_hosts, state, requested_by, submitted_at)
		VALUES ($1, 'custom_mcp', 'https://mcp.example.org/x', 'mcp', true, '{}', ARRAY['mcp.example.org'], 'submitted', $2, now())`, project, j.user("requester@autotest.local"))
	request := j.text(`SELECT id::text FROM centry.connector_requests ORDER BY id DESC LIMIT 1`)
	// An entry that holds a header, a base address and a client already.
	j.exec(`INSERT INTO elitea_mcp.prebuilt_servers (catalogue_key, display_name, server_url, base_url, client_id, timeout_seconds, headers, enabled)
		VALUES ('journey_docs', 'Old', 'https://docs.example.org/old', 'https://docs.example.org/api', 'client-1', 45, '{"X-Team":"` + e2eSecretKey + `"}'::jsonb, true)`)
	planID, made := j.plan("plan_toolkit_access", `{"toolkit_types":[{"type":"jira","availability":"restricted","project_ids":["`+project.String()+`"],"reason":"pilot"}],`+
		`"mcp_servers":[{"key":"journey_docs","display_name":"Docs","url":"https://docs.example.org/mcp"}],`+
		`"connector_requests":[{"request_id":"`+request+`","decision":"approve"}]}`)
	if strings.Contains(string(mustJSON(made)), e2eSecretKey) {
		t.Fatal("a header value is in the plan the tool answered")
	}
	j.confirmAndApply(planID)
	if got := j.text(`SELECT availability FROM centry.toolkit_type_policy WHERE toolkit_type = 'jira'`); got != "restricted" {
		t.Fatalf("policy %s", got)
	}
	if got := j.text(`SELECT availability FROM centry.toolkit_type_project_grant WHERE toolkit_type = 'jira' AND project_id = $1`, project); got != "enabled" {
		t.Fatalf("grant %s", got)
	}
	// The entry was replaced whole by the route, with what the plan did not change
	// written back as it was.
	if got := j.text(`SELECT display_name || '|' || server_url || '|' || base_url || '|' || client_id || '|' || timeout_seconds::text || '|' || (headers->>'X-Team')
		FROM elitea_mcp.prebuilt_servers WHERE catalogue_key = 'journey_docs'`); got != "Docs|https://docs.example.org/mcp|https://docs.example.org/api|client-1|45|"+e2eSecretKey {
		t.Fatalf("the entry: %s", got)
	}
	if got := j.text(`SELECT state FROM centry.connector_requests WHERE id = $1`, request); got != "approved" {
		t.Fatalf("request %s", got)
	}
	// The header value was written back to the entry and nowhere else.
	j.assertNoSecretInTheRecords(e2eSecretKey)
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

func TestJourneyAddAProviderFromPlanThroughTheKeyToTheRowsAndTheDefault(t *testing.T) {
	j := newJourney(t)
	arguments := `{"name":"journey vllm","provider_type":"vllm","api_base":"https://llm.example.org/v1",` +
		`"models":[{"title":"journey-chat","name":"qwen-27b","input_price_per_1m_tokens":0.5,"output_price_per_1m_tokens":1.5}]}`
	planID, made := j.plan("plan_add_llm_provider", arguments)
	if made["level"] != "critical" || made["state"] != "pending_slots" {
		t.Fatalf("%v", made)
	}
	// A client cannot apply it; the person fills the slot and applies in the console.
	j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if got := j.text(`SELECT state FROM elitea_auth.admin_plans WHERE id = $1`, planID); got == "applied" || j.text(`SELECT count(*)::text FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1`, planID) != "0" {
		t.Fatalf("a critical plan was applied by a client: %s", got)
	}
	if status, page := j.console(http.MethodPut, "/api/v2/console/plans/"+planID+"/slots/0", map[string]string{"secret": e2eSecretKey}, true); status/100 != 2 {
		t.Fatalf("the slot: %d %v", status, page)
	}
	digest := j.digestOf(planID)
	body := map[string]string{"digest": digest, "typed_name": "journey vllm"}
	// Without a recent sign-in the critical route refuses, whoever vouches.
	if status, page := j.console(http.MethodPost, "/api/v2/console/plans/"+planID+"/apply", body, false); status/100 == 2 && page["state"] == "applied" {
		t.Fatalf("applied without a recent sign-in: %v", page)
	}
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1 AND status = 'committed'`, planID) != "0" {
		t.Fatal("a step ran without a recent sign-in")
	}
	status, page := j.console(http.MethodPost, "/api/v2/console/plans/"+planID+"/apply", body, true)
	if status/100 != 2 || page["state"] != "applied" {
		t.Fatalf("the console apply: %d %v %v", status, page["outcome_code"], j.receipts(planID))
	}
	facts := newPlanFacts(j.pool)
	provider, found, err := facts.ProviderOf(t.Context(), "journey vllm")
	if err != nil || !found || provider.Type != "vllm" {
		t.Fatalf("the provider: %+v %v %v", provider, found, err)
	}
	schema, _ := facts.schema()
	if stored := j.text(`SELECT data::text FROM ` + schema + `.configuration WHERE elitea_title = 'journey vllm'`); strings.Contains(stored, e2eSecretKey) {
		t.Fatalf("the key is stored in the clear: %s", stored)
	}
	// The model is offered to every project, which the default needs.
	var data string
	if err := j.pool.QueryRow(t.Context(), `SELECT data::text FROM `+schema+`.configuration WHERE elitea_title = 'journey-chat' AND shared = true`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	_ = json.Unmarshal([]byte(data), &row)
	if grant := configurationapp.ReadModelGrant(row); grant.Scope != configurationapp.ModelShareScopeAll || row["name"] != "qwen-27b" {
		t.Fatalf("the model: %s", data)
	}
	// The price is under the gateway's provider, and out of the price sync.
	price, err := facts.ModelPrice(t.Context(), "vllm", "qwen-27b")
	if err != nil || !price.Found || !price.Overridden || !strings.HasPrefix(price.Columns[0], "0.5") || !strings.HasPrefix(price.Columns[1], "1.5") {
		t.Fatalf("the price: %+v %v", price, err)
	}
	if receipts := j.receipts(planID); len(receipts) != 3 {
		t.Fatalf("receipts %v", receipts)
	}

	// The default model: the platform's own admission marks the model usable when
	// it is written (this stack composes none, so the mark is set here), and a
	// plan for the same provider goes on with it, makes no second provider and
	// sets the default through the real eligibility rule.
	j.exec(`UPDATE ` + schema + `.configuration SET status_ok = true WHERE shared = true`)
	again, madeAgain := j.plan("plan_add_llm_provider", `{"name":"journey vllm","provider_type":"vllm","api_base":"https://other.example.org/v1",`+
		`"models":[{"title":"journey-chat","name":"qwen-27b"}],"default_model":"journey-chat"}`)
	if madeAgain["level"] == "critical" || strings.Contains(string(mustJSON(madeAgain)), "provider.create") {
		t.Fatalf("the plan creates the provider again: %v", madeAgain)
	}
	if applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+again+`"}`); applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("the plan that goes on: http %d %+v", status, applied)
	}
	if j.defaults.current() != "qwen-27b" {
		t.Fatalf("the default is %q", j.defaults.current())
	}
	j.assertNoSecretInTheRecords(e2eSecretKey)
	// The address and the key of the provider are what the first plan stored.
	if got := j.text(`SELECT data->>'api_base' FROM ` + schema + `.configuration WHERE elitea_title = 'journey vllm'`); got != "https://llm.example.org/v1" {
		t.Fatalf("the address changed to %s", got)
	}
}

// A step that fails says which registered code ended the plan and, on its receipt,
// the code the route refused with, never the text of its answer.
func TestJourneyAFailedStepSaysTheCodeOfTheRoute(t *testing.T) {
	j := newJourney(t)
	project := objectids.ProjectIDFromTestNumber(7412)
	j.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ($1, 'journey bare', $2, '{}', true)`, project, j.person)
	// A request for a project that has no configuration store: the route refuses
	// the approval with a code of its own.
	j.exec(`INSERT INTO centry.connector_requests (project_id, target_kind, target, toolkit_type, platform_wide, project_ids, egress_hosts, state, requested_by, submitted_at)
		VALUES ($1, 'custom_mcp', 'https://mcp.example.org/x', 'mcp', false, ARRAY[$1::uuid], ARRAY['mcp.example.org'], 'submitted', $2, now())`, project, j.user("requester2@autotest.local"))
	request := j.text(`SELECT id::text FROM centry.connector_requests ORDER BY id DESC LIMIT 1`)
	planID, _ := j.plan("plan_toolkit_access", `{"connector_requests":[{"request_id":"`+request+`","decision":"approve"}]}`)
	digest, target := j.pageOf(planID)
	if status, page := j.console(http.MethodPost, "/api/v2/console/plans/"+planID+"/confirm", map[string]string{"digest": digest, "typed_name": target}, true); status/100 != 2 {
		t.Fatalf("confirm: %d %v", status, page)
	}
	applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied == nil || applied.StructuredContent["state"] == "applied" {
		t.Fatalf("the approval went through: %+v", applied)
	}
	receipt := j.receipts(planID)[0]
	if !strings.HasPrefix(receipt, "failed||") || !strings.HasSuffix(receipt, ":connector_request_state_conflict") || strings.Contains(receipt, "configuration store") {
		t.Fatalf("the receipt: %q", receipt)
	}
	if got := j.text(`SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, planID); strings.Contains(got, ":") {
		t.Fatalf("the plan's outcome carries the route's code: %q", got)
	}
}
