package api

// The admin assistant prepares plans through the composed router (ADR-0064
// section 4; story 3830): with the deployment's writes on, every plan tool of
// the assistant's list makes a plan, through CallAdminTool as the worker calls
// it, and apply_plan stays refused there.
//
// The first version of the assistant's gate refused the plan step of every plan
// tool ("the console assistant reads"); the tests of the gate and of the list
// passed because none called a plan tool with the writes on.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
)

var assistantPlanProject = objectids.ProjectIDFromTestNumber(7411)

// assistantPlanTurn is an assistant turn of a person who holds every permission
// a plan tool reaches, with the writes of the deployment on.
func assistantPlanTurn(t *testing.T) *assistantTurn {
	t.Helper()
	slot := adminmcp.NewAssistantSlot()
	j := newJourney(t, func(cfg *RouterConfig) { cfg.AdminAssistant = slot })
	j.setSwitch(agenticadmin.KeyAssistantEnabled, true)
	j.setSwitch(agenticadmin.KeyAssistantModelInternal, true)
	j.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
	        VALUES ($1, 'assistant-plan', $2, '{}', true)`, assistantPlanProject, j.person)
	j.settle()
	turn := &assistantTurn{f: j.adminMCPFixture, slot: slot, person: j.person}
	turn.session = j.browserSession(j.person)
	return turn
}

// The tools the assistant is offered with the writes on are pinned in a golden:
// the test takes the plan tools from it, so a new plan tool needs its arguments
// here or the test fails.
func assistantPlanToolNames(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("v2", "adminmcp", "testdata", "tools", "assistant_writes_on.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range golden.Tools {
		if strings.HasPrefix(tool.Name, "plan_") {
			names = append(names, tool.Name)
		}
	}
	if len(names) == 0 {
		t.Fatal("the golden of the assistant with writes on lists no plan tool")
	}
	return names
}

func TestEveryPlanToolOfTheAssistantMakesAPlanThroughTheComposedServer(t *testing.T) {
	turn := assistantPlanTurn(t)
	role := (&journey{adminMCPFixture: turn.f}).centralRole()
	other := turn.f.user("assistant-plan-target@autotest.local")
	arguments := map[string]string{
		"plan_add_llm_provider": `{"name":"assistant vllm","provider_type":"vllm","api_base":"https://llm.example.org/v1",` +
			`"models":[{"title":"assistant-chat","name":"qwen-27b"}]}`,
		"plan_branding_and_email": `{"branding":{"values":{"product_name":"Assistant name"}}}`,
		"plan_onboard_team": `{"project_name":"assistant team","monthly_limit":250,"members":[{"email":"assistant.ann@example.org","role":"` +
			role + `"}]}`,
		"plan_set_budget": `{"project_id":"` + assistantPlanProject.String() + `","monthly_limit":120,"soft_alert_pct":70}`,
		"plan_sso_setup": `{"identity_provider":{"key":"assistant_sso","kind":"oidc","display_name":"Assistant sign-in","client_key_slot":true,` +
			`"oidc":{"issuer":"https://login.example.org","client_id":"assistant-client","redirect_uri":"https://app.example.org/callback",` +
			`"login_domains":["example.org"]}}}`,
		"plan_toolkit_access":               `{"mcp_servers":[{"key":"assistant_docs","display_name":"Docs","url":"https://docs.example.org/mcp"}]}`,
		"plan_update_configuration_section": `{"section":"markdown_images","values":{"mode":"open","hosts":["images.example.org"]}}`,
		"plan_user_lifecycle":               `{"action":"suspend","users":[{"user_id":"` + other.String() + `"}]}`,
	}
	credential := turn.issue()
	for _, name := range assistantPlanToolNames(t) {
		args, known := arguments[name]
		if !known {
			t.Errorf("%s is a plan tool of the assistant and has no arguments in this test", name)
			continue
		}
		answer, err := turn.call(credential, name, args)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		planID, _ := answer.StructuredContent["plan_id"].(string)
		if answer.IsError || !strings.HasPrefix(planID, "pl_") {
			t.Errorf("%s made no plan: %+v", name, answer)
		}
		if strings.Contains(string(mustJSON(answer)), adminaccess.CodeTokenCriticalAction) {
			t.Errorf("%s was refused by the gate of the assistant: %+v", name, answer)
		}
	}
}

func TestTheAssistantCannotApplyAPlanThroughTheComposedServer(t *testing.T) {
	turn := assistantPlanTurn(t)
	credential := turn.issue()
	made, err := turn.call(credential, "plan_set_budget",
		`{"project_id":"`+assistantPlanProject.String()+`","monthly_limit":120,"soft_alert_pct":70}`)
	if err != nil || made.IsError {
		t.Fatalf("plan_set_budget: %+v, %v", made, err)
	}
	planID, _ := made.StructuredContent["plan_id"].(string)
	for _, name := range []string{"apply_plan", "discard_plan"} {
		if _, err := turn.call(credential, name, `{"plan_id":"`+planID+`"}`); refusedWith(err) != string(faults.AdminAssistantToolNotOffered) {
			t.Errorf("%s: %v, want admin_assistant.tool_not_offered", name, err)
		}
	}
	// The plan is still there, unapplied.
	var applied int
	if err := turn.f.pool.QueryRow(turn.ctx(), `SELECT count(*) FROM gateway.project_budget WHERE project_id = $1`, assistantPlanProject).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 0 {
		t.Errorf("a budget exists after the assistant's plan: %d rows", applied)
	}
}
