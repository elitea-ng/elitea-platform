package adminmcp

// The review of the three plan tools: what a plan shows and keeps of what the
// platform already holds (roles, servers, requests, prices), and what a step
// sends back to a route that replaces a whole row.

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

func diffText(made plans.NewPlan) string {
	var all strings.Builder
	for _, field := range made.Diff {
		all.WriteString(field.Field + "=" + string(field.After) + " before=" + string(field.Before) + "\n")
	}
	return all.String()
}

// A custom role with an administrative right is not a role this tool gives, and
// what a role allows is in the confirmation and in the hash of the step.
func TestAnOnboardPlanShowsWhatARoleAllowsAndRefusesAnAdministrativeRole(t *testing.T) {
	r := newWriteRig(t)
	r.facts.roles[objectids.ProjectID{}] = append(standardRoles(), RoleInfo{Name: "ops", Permissions: []string{"configuration.roles.roles.edit"}})
	if _, err := r.onboardPlan(t, `{"project_name":"New","members":[{"email":"a@example.org","role":"ops"}]}`); argumentOf(err) != "members" {
		t.Fatalf("an administrative role was not refused: %v", err)
	}
	if _, err := r.onboardPlan(t, `{"project_name":"New","members":[{"email":"a@example.org","role":"editor"}],"also_add_to_project_ids":["`+p12.String()+`"]}`); err != nil {
		t.Fatal(err)
	}
	shown := diffText(r.maker.made[0])
	for _, want := range []string{"role.editor.allows", "permission_count", "Twelve", "project." + p12.String() + ".name"} {
		if !strings.Contains(shown, want) {
			t.Errorf("the diff lacks %q:\n%s", want, shown)
		}
	}
	// A permission that the role gains changes the hash of the step.
	kinds := OnboardKinds(r.onboard)
	params := json.RawMessage(`{"new_project":true,"project_name":"New","role":"editor","emails":["a@example.org"]}`)
	before := stateOf(t, kindNamed(t, kinds, KindOnboardMembers), params)
	r.facts.roles[objectids.ProjectID{}] = []RoleInfo{{Name: "admin"}, {Name: "editor", Permissions: []string{"projects.projects.view", "projects.projects.edit"}}, {Name: "viewer"}}
	if stateOf(t, kindNamed(t, kinds, KindOnboardMembers), params) == before {
		t.Fatal("a permission of the role did not change the hash")
	}
}

// The steps after the project take its id from the receipt, and a plan whose
// project step left no receipt cannot go on.
func TestTheStepsAfterTheProjectNeedItsReceipt(t *testing.T) {
	r := newWriteRig(t)
	kinds := OnboardKinds(r.onboard)
	params := json.RawMessage(`{"new_project":true,"project_name":"New","role":"viewer","emails":["a@example.org"]}`)
	r.facts.names["New"] = objectids.ProjectIDFromTestNumber(77)
	if _, err := kindNamed(t, kinds, KindOnboardMembers).Run(context.Background(), steprunner.Facts{}, params); err == nil {
		t.Fatal("a step found the project by its name")
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("a route was called")
	}
}

// A person's sign-in that the runner admitted is carried to every route a step
// calls, and the other way round.
func TestEveryStepCarriesTheRunnersSignInDecision(t *testing.T) {
	r := newWriteRig(t)
	if _, err := r.providerPlan(t, providerArguments); err != nil {
		t.Fatal(err)
	}
	r.facts.providers["Lab vLLM"] = ProviderRow{ID: "cfg-1", Type: "vllm", APIBase: "https://llm.example.org/v1"}
	kinds := ProviderKinds(r.prov)
	for _, recent := range []bool{true, false} {
		r.caller.calls = nil
		for _, step := range r.maker.made[0].Steps[1:] {
			if _, err := kindNamed(t, kinds, step.Kind).Run(context.Background(), steprunner.Facts{SignedInRecently: recent}, step.Params); err != nil {
				t.Fatal(err)
			}
		}
		for _, call := range r.caller.calls {
			if call.SignedInRecently != recent {
				t.Fatalf("%s carries %v, want %v", call.Route, call.SignedInRecently, recent)
			}
		}
	}
}

func TestAProviderOfATypeTheToolCannotSendIsRefusedBeforeAKeyIsAsked(t *testing.T) {
	r := newWriteRig(t)
	for _, kind := range []string{"azure_open_ai", "open_ai_azure", "ai_dial", "amazon_bedrock", "vertex_ai"} {
		_, err := r.providerPlan(t, `{"name":"X","provider_type":"`+kind+`","api_base":"https://a.example.org"}`)
		if argumentOf(err) != "provider_type" {
			t.Errorf("%s: %v", kind, err)
		}
	}
	for _, base := range []string{"https://a.example.org/v1?key=1", "https://a.example.org/v1#x", "ftp://a.example.org"} {
		_, err := r.providerPlan(t, `{"name":"X","provider_type":"vllm","api_base":"`+base+`"}`)
		if argumentOf(err) != "api_base" {
			t.Errorf("%s: %v", base, err)
		}
	}
	if len(r.maker.made) != 0 {
		t.Fatal("a plan was made")
	}
}

func TestAnHTTPAddressIsMarkedAsNotEncrypted(t *testing.T) {
	r := newWriteRig(t)
	if _, err := r.providerPlan(t, `{"name":"Lab","provider_type":"vllm","api_base":"http://10.0.0.5:8000/v1"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.maker.made[0].Summary, "not encrypted") {
		t.Fatalf("%s", r.maker.made[0].Summary)
	}
}

// The price row is keyed by the gateway's provider, the unnamed columns are sent
// back as they are, and the plan says that a set price leaves the price sync.
func TestThePriceStepUsesTheGatewaysProviderAndKeepsTheColumnsItDoesNotName(t *testing.T) {
	r := newWriteRig(t)
	r.facts.prices["vllm|qwen-27b"] = PriceRow{Found: true, Columns: [6]string{"0.1", "0.2", "3", "4", "5", "6"}}
	if _, err := r.providerPlan(t, providerArguments); err != nil {
		t.Fatal(err)
	}
	made := r.maker.made[0]
	if !strings.Contains(made.Summary, "price sync") || !strings.Contains(diffText(made), ".price_sync=false") {
		t.Fatalf("the plan does not say that the price leaves the sync:\n%s\n%s", made.Summary, diffText(made))
	}
	kinds := ProviderKinds(r.prov)
	var priceStep plans.StepSpec
	for _, step := range made.Steps {
		if step.Kind == KindProviderPrice {
			priceStep = step
		}
	}
	if _, err := kindNamed(t, kinds, KindProviderPrice).Run(context.Background(), steprunner.Facts{}, priceStep.Params); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(r.caller.calls[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["provider"] != "vllm" || body["input_cost_per_1m_tokens"] != 0.5 || body["output_cost_per_1m_tokens"] != 1.5 ||
		body["input_cost_per_1m_seconds"] != 3.0 || body["output_cost_per_1m_characters"] != 6.0 {
		t.Fatalf("%v", body)
	}
	// An open_ai provider at the OpenAI origin keeps the key openai; at another
	// origin the gateway serves it as vllm.
	r2 := newWriteRig(t)
	if _, err := r2.providerPlan(t, `{"name":"A","provider_type":"open_ai","api_base":"https://api.openai.com/v1","models":[{"title":"m","name":"gpt","input_price_per_1m_tokens":1}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.providerPlan(t, `{"name":"B","provider_type":"open_ai","api_base":"https://llm.example.org/v1","models":[{"title":"m","name":"gpt","input_price_per_1m_tokens":1}]}`); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, made := range r2.maker.made {
		for _, step := range made.Steps {
			if step.Kind == KindProviderPrice {
				var params providerParams
				_ = json.Unmarshal(step.Params, &params)
				keys = append(keys, params.ProviderKey)
			}
		}
	}
	if !slices.Equal(keys, []string{"openai", "vllm"}) {
		t.Fatalf("%v", keys)
	}
}

// The model is made available to every project, which the default needs, and
// the default is named by the name at the provider that the route lists its
// candidates by.
func TestTheModelIsOfferedToEveryProjectAndTheDefaultStepNamesItByItsNameAtTheProvider(t *testing.T) {
	r := newWriteRig(t)
	if _, err := r.providerPlan(t, providerArguments); err != nil {
		t.Fatal(err)
	}
	kinds := ProviderKinds(r.prov)
	for _, step := range r.maker.made[0].Steps {
		if step.Kind == KindProviderModel || step.Kind == KindProviderDefault {
			if _, err := kindNamed(t, kinds, step.Kind).Run(context.Background(), steprunner.Facts{}, step.Params); err != nil {
				t.Fatal(err)
			}
		}
	}
	first, last := r.caller.calls[0], r.caller.calls[len(r.caller.calls)-1]
	if !strings.Contains(string(first.Body), `"share_scope":"all"`) || !strings.Contains(diffText(r.maker.made[0]), "all projects") {
		t.Fatalf("%s", first.Body)
	}
	if string(last.Body) != `{"model_name":"qwen-27b"}` {
		t.Fatalf("%s", last.Body)
	}
}

// After a failed middle step the plan goes on with the provider that exists.
func TestAPlanGoesOnWithAProviderOfTheSameNameAndType(t *testing.T) {
	r := newWriteRig(t)
	r.facts.providers["Lab vLLM"] = ProviderRow{ID: "cfg-1", Type: "vllm", APIBase: "https://llm.example.org/v1"}
	r.facts.models["lab-chat"] = ModelRow{Name: "qwen-27b", Provider: "Lab vLLM"}
	if _, err := r.providerPlan(t, providerArguments); err != nil {
		t.Fatal(err)
	}
	made := r.maker.made[0]
	for _, step := range made.Steps {
		if step.Kind == KindProviderCreate || step.Slot {
			t.Fatalf("the plan creates the provider again: %v", stepKinds(made))
		}
	}
	if got := stepKinds(made); !slices.Equal(got, []string{KindProviderModel, KindProviderPrice, KindProviderCheck, KindProviderDefault}) {
		t.Fatalf("%v", got)
	}
	if level, _ := LevelOfSpecs(made.Steps); !strings.Contains(made.Summary, "exists already") || level == plans.LevelCritical {
		t.Fatalf("%s", made.Summary)
	}
	// Another type under the same name is not the same provider.
	r.facts.providers["Lab vLLM"] = ProviderRow{ID: "cfg-1", Type: "anthropic"}
	if _, err := r.providerPlan(t, providerArguments); argumentOf(err) != "name" {
		t.Fatalf("%v", err)
	}
}

func serverArguments(extra string) string {
	return `{"mcp_servers":[{"key":"docs","display_name":"Docs","url":"https://docs.example.org/mcp"` + extra + `}]}`
}

// The route replaces the whole entry: what the plan does not change is sent back
// as stored, and no header value is in the plan, its hash input or a result.
func TestAnExistingServerKeepsItsHeadersBaseAndClientAndTheyStayOutOfThePlan(t *testing.T) {
	r := newWriteRig(t)
	r.facts.servers["docs"] = mcpregistry.PrebuiltServer{
		Key: "docs", DisplayName: "Old", ServerURL: "https://docs.example.org/old", BaseURL: "https://docs.example.org/api", ClientID: "client-1",
		TimeoutSeconds: 45, Headers: map[string]string{"X-Team": secretKey}, Enabled: true,
	}
	if _, err := r.accessPlan(t, serverArguments(``)); err != nil {
		t.Fatal(err)
	}
	made := r.maker.made[0]
	encoded, _ := json.Marshal(made)
	if strings.Contains(string(encoded), secretKey) || strings.Contains(diffText(made), secretKey) {
		t.Fatal("a header value is in the plan")
	}
	for _, want := range []string{"X-Team", "client-1", "https://docs.example.org/api", "Old", "45"} {
		if !strings.Contains(diffText(made), want) {
			t.Errorf("the diff lacks %q:\n%s", want, diffText(made))
		}
	}
	if _, err := kindNamed(t, AccessKinds(r.access), KindAccessMCPServer).Run(context.Background(), steprunner.Facts{}, made.Steps[0].Params); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(r.caller.calls[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	headers, _ := body["headers"].(map[string]any)
	if body["base_url"] != "https://docs.example.org/api" || body["client_id"] != "client-1" || body["timeout"] != 45.0 || headers["X-Team"] != secretKey {
		t.Fatalf("the entry was not written back whole: %v", body)
	}
	// A header that changed after the plan was made makes the plan stale.
	before := stateOf(t, kindNamed(t, AccessKinds(r.access), KindAccessMCPServer), made.Steps[0].Params)
	entry := r.facts.servers["docs"]
	entry.Headers = map[string]string{"X-Team": "x", "X-New": "y"}
	r.facts.servers["docs"] = entry
	if stateOf(t, kindNamed(t, AccessKinds(r.access), KindAccessMCPServer), made.Steps[0].Params) == before {
		t.Fatal("a header the plan did not see did not change the hash")
	}
}

// A stored client secret stays with the origins it was entered for: a plan that
// would move the entry needs the secret again, which the tool does not take.
func TestAServerThatNeedsTheClientSecretAgainIsRefusedWhilePlanning(t *testing.T) {
	r := newWriteRig(t)
	r.facts.servers["docs"] = mcpregistry.PrebuiltServer{
		Key: "docs", DisplayName: "Docs", ServerURL: "https://other.example.net/mcp", ClientSecretRef: "ref", TokenURL: "https://auth.example.net/token", Enabled: true,
	}
	_, err := r.accessPlan(t, serverArguments(``))
	if argumentOf(err) != "mcp_servers.client_secret_needed" {
		t.Fatalf("%v", err)
	}
	// The same origin is a change of path only.
	entry := r.facts.servers["docs"]
	entry.ServerURL = "https://docs.example.org/other"
	r.facts.servers["docs"] = entry
	if _, err := r.accessPlan(t, serverArguments(``)); err != nil {
		t.Fatal(err)
	}
}

func TestAnAddressWithAQueryOrAFragmentIsRefusedAndKeysThatDoNotSurviveToo(t *testing.T) {
	r := newWriteRig(t)
	for _, url := range []string{"https://a.example.org/mcp?token=1", "https://a.example.org/mcp#x", "https://a.example.org/mcp?"} {
		if _, err := r.accessPlan(t, `{"mcp_servers":[{"key":"a","display_name":"x","url":"`+url+`"}]}`); argumentOf(err) != "mcp_servers" {
			t.Errorf("%s: %v", url, err)
		}
	}
	for _, key := range []string{"a%2Fb", "a/b", "a b%", "../x", "A\\u0301", "é"} {
		if _, err := r.accessPlan(t, `{"mcp_servers":[{"key":"`+key+`","display_name":"x","url":"https://a.example.org"}]}`); argumentOf(err) != "mcp_servers" {
			t.Errorf("%q: %v", key, err)
		}
	}
	if _, err := r.accessPlan(t, `{"toolkit_types":[{"type":"a:b","availability":"enabled"}]}`); argumentOf(err) != "toolkit_types" {
		t.Errorf("%v", err)
	}
	// The key that the plan names is the key the route stores.
	if _, err := r.accessPlan(t, `{"mcp_servers":[{"key":"MCP_Docs Server","display_name":"x","url":"https://a.example.org"}]}`); err != nil {
		t.Fatal(err)
	}
	var params accessParams
	_ = json.Unmarshal(r.maker.made[0].Steps[0].Params, &params)
	if params.Key != mcpregistry.NormalizeCatalogueKey("MCP_Docs Server") || params.Key != "docs_server" {
		t.Fatalf("%q", params.Key)
	}
}

// Approving a request is no longer blind: the target, where data would go and the
// projects are in the diff as data and in the hash.
func TestAConnectorRequestShowsWhatItAsksForAndItsHashCoversIt(t *testing.T) {
	r := newWriteRig(t)
	r.facts.requests[request1] = ConnectorState{
		State: "submitted", Changed: "t1", Kind: "custom_mcp", Target: "https://mcp.example.org/<script>x</script>", ToolkitType: "mcp",
		ProjectIDs: []string{p12.String()}, EgressHosts: []string{"b.example.org", "a.example.org"},
	}
	if _, err := r.accessPlan(t, `{"connector_requests":[{"request_id":"`+request1.String()+`","decision":"approve"}]}`); err != nil {
		t.Fatal(err)
	}
	made := r.maker.made[0]
	shown := diffText(made)
	for _, want := range []string{"asks_for", "a.example.org", "b.example.org", "custom_mcp", "Twelve", p12.String()} {
		if !strings.Contains(shown, want) {
			t.Errorf("the diff lacks %q:\n%s", want, shown)
		}
	}
	for _, field := range made.Diff {
		if strings.HasSuffix(field.Field, "asks_for") && !json.Valid(field.After) {
			t.Fatal("what the request asks for is not data")
		}
	}
	kinds := AccessKinds(r.access)
	before := stateOf(t, kindNamed(t, kinds, KindAccessConnector), made.Steps[0].Params)
	row := r.facts.requests[request1]
	row.EgressHosts = append(slices.Clone(row.EgressHosts), "evil.example.org")
	r.facts.requests[request1] = row
	if stateOf(t, kindNamed(t, kinds, KindAccessConnector), made.Steps[0].Params) == before {
		t.Fatal("an added egress host did not change the hash")
	}
}

// A refusal of a route says its own code, never its text.
func TestARefusalCarriesTheRoutesCodeAndNeverItsText(t *testing.T) {
	cases := map[string]string{
		`{"error":"the key ` + secretKey + ` is wrong","code":"reauthentication_required"}`:   "reauthentication_required",
		`{"error":{"message":"` + secretKey + `","type":"x","code":"invalid_request.field"}}`: "invalid_request.field",
		`{"error":"` + secretKey + `"}`:                    "",
		`{"code":"This is a sentence ` + secretKey + `."}`: "",
		`not json`: "",
	}
	for body, want := range cases {
		if got := routeReasonOf([]byte(body)); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	caller := &fakeCaller{reply: Reply{Status: http.StatusUnauthorized, Body: []byte(`{"code":"reauthentication_required"}`)}}
	_, err := callRoute(context.Background(), caller, RouteCall{})
	var carrier interface{ RouteReason() string }
	if !asCarrier(err, &carrier) || carrier.RouteReason() != "reauthentication_required" || strings.Contains(err.Error(), "reauth") {
		t.Fatalf("%v", err)
	}
}

func asCarrier(err error, into *interface{ RouteReason() string }) bool {
	for err != nil {
		if carrier, ok := err.(interface{ RouteReason() string }); ok {
			*into = carrier
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}

// A plan that stopped after some steps says what stays applied.
func TestAPlanThatStoppedSaysWhatStaysApplied(t *testing.T) {
	plan := plans.Plan{
		ID: "pl_x", State: plans.StateFailed,
		Steps:    []plans.StepInfo{{Index: 0, Kind: KindProviderCreate}, {Index: 1, Kind: KindProviderModel}},
		Receipts: []plans.Receipt{{Step: 0, Status: plans.ReceiptCommitted, ID: "provider:abc"}, {Step: 1, Status: plans.ReceiptFailed, ErrorCode: "x:y"}},
	}
	view := viewOf(plan, "")
	if !strings.Contains(view.Message, "1 of 2 steps were applied") || !strings.Contains(view.Message, "provider:abc") ||
		strings.Contains(view.Message, "x:y") {
		t.Fatalf("%q", view.Message)
	}
	plan.Receipts = nil
	if viewOf(plan, "").Message != "" {
		t.Fatal("a plan that applied nothing has a note")
	}
}
