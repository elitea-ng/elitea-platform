package eliteacore_test

// The setup step of a team import (issue 4113) on the production migration
// chain, with the delegation use case, the tier writer, the credential
// resolver and the model catalogue replaced by fakes that record what the
// import asked of them. The rule under test: the import approves nothing
// unless the person's own request says so and the person holds the right.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	appgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	setupApproveRight = "models.applications.application.update"
	setupRoute        = "/elitea_core/team_import/prompt_lib/00000000-0000-0000-0000-000000000001"
	setupPlanRoute    = "/elitea_core/team_import_setup/prompt_lib/00000000-0000-0000-0000-000000000001"
)

// setupDelegations records the calls the import makes to the delegation use
// case. Approve is the call that matters: it is the only way a grant becomes
// approved.
type setupDelegations struct {
	mu             sync.Mutex
	governed       bool
	secondApprover bool
	proposed       int
	approved       []objectids.UserID
}

func (d *setupDelegations) ApprovalMode(context.Context, objectids.ProjectID) (bool, bool) {
	return d.governed, d.secondApprover
}

func (d *setupDelegations) Propose(_ context.Context, req appgrants.ProposeRequest) (appgrants.View, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.proposed++
	return appgrants.View{Grant: dg.Grant{State: dg.StatePending, Governed: d.governed}}, nil
}

func (d *setupDelegations) Approve(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.ObjectID,
	approver objectids.UserID, _ []dg.Item) (appgrants.View, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.approved = append(d.approved, approver)
	return appgrants.View{Grant: dg.Grant{State: dg.StateApproved}}, nil
}

func (d *setupDelegations) List(context.Context, objectids.ProjectID, objectids.ApplicationID, bool) ([]appgrants.View, error) {
	return nil, nil
}

type setupTiers struct{ raised []agentlifecycle.Tier }

func (s *setupTiers) RaiseNewAgentTierTx(_ context.Context, _ pgx.Tx, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.UserID, tier agentlifecycle.Tier) error {
	s.raised = append(s.raised, tier)
	return nil
}

// setupDefinitions says a github toolkit has one credential field.
type setupDefinitions struct{}

func (setupDefinitions) ToolkitSettingsDefinitions(toolkitType string) (map[string]any, map[string]any, bool, error) {
	if toolkitType != "github" {
		return nil, nil, false, nil
	}
	return map[string]any{"github": map[string]any{"metadata": map[string]any{"section": "credentials"}}},
		map[string]any{"github_configuration": map[string]any{"configuration_types": []any{"github"}}}, true, nil
}

// setupValidator refuses the credential titled "not-mine": the one of another
// person or another project, which the real resolver cannot see.
type setupValidator struct{}

func (setupValidator) Resolve(_ context.Context, req configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error) {
	reference, _ := req.Settings["github_configuration"].(map[string]any)
	if reference["elitea_title"] == "not-mine" {
		return nil, &configurationapp.CurrentToolkitSettingsValidationError{Violations: []configurationapp.CurrentToolkitSettingsViolation{
			{Field: "github_configuration", Code: configurationapp.CurrentToolkitConfigurationForbiddenCode}}}
	}
	return req.Settings, nil
}

type setupRunCaps struct{}

func (setupRunCaps) Get(context.Context) (platformconfig.RunCaps, error) {
	return platformconfig.RunCaps{Tiers: map[agentlifecycle.Tier]platformconfig.TierRunCaps{
		agentlifecycle.TierLow: {MaxToolCalls: 200}, agentlifecycle.TierHigh: {MaxToolCalls: 50},
	}}, nil
}

type setupLowTier struct{}

func (setupLowTier) AgentRiskTier(context.Context, objectids.ProjectID, objectids.ApplicationID) (string, error) {
	return "low", nil
}

// setupCatalogue holds one model, so a choice of another is a choice the catalogue does not hold.
type setupCatalogue struct{}

func (setupCatalogue) Get(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
	return configurationapp.CurrentModelCatalogResponse{Total: 1, Items: []configurationapp.CurrentModelCatalogItem{{Name: "thinker", ProjectID: projectOf(1)}}}, nil
}

type setupEnv struct {
	router      chi.Router
	pool        *pgxpool.Pool
	delegations *setupDelegations
	tiers       *setupTiers
}

func newSetupEnv(t *testing.T, delegations *setupDelegations, permissions ...string) *setupEnv {
	t.Helper()
	return newSetupEnvWith(t, delegations, nil, permissions...)
}

func optionsOf(extra func(*pgxpool.Pool) []eliteacore.Option, pool *pgxpool.Pool) []eliteacore.Option {
	if extra == nil {
		return nil
	}
	return extra(pool)
}

func newSetupEnvWith(t *testing.T, delegations *setupDelegations, extra func(*pgxpool.Pool) []eliteacore.Option, permissions ...string) *setupEnv {
	t.Helper()
	pool := newImportLinkPool(t)
	checker, err := workerruncaps.NewChecker(setupRunCaps{}, setupLowTier{})
	if err != nil {
		t.Fatalf("run caps: %v", err)
	}
	env := &setupEnv{pool: pool, delegations: delegations, tiers: &setupTiers{}}
	handler := eliteacore.NewHandler(pool, append([]eliteacore.Option{
		eliteacore.WithPermissionResolver(tkReuseResolver{permissions}),
		eliteacore.WithRunCapsChecker(checker),
		eliteacore.WithImportDelegations(delegations),
		eliteacore.WithImportTierSetter(env.tiers),
		eliteacore.WithImportToolkitSettings(setupDefinitions{}, setupValidator{}),
	}, optionsOf(extra, pool)...)...)
	env.router = chi.NewRouter()
	env.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			user := auth.User{ID: importLinkPrincipal.String()}
			next.ServeHTTP(w, request.WithContext(auth.ContextWithUser(request.Context(), user)))
		})
	})
	env.router.Post("/elitea_core/team_import/prompt_lib/{projectID}", handler.TeamImportPost)
	env.router.Post("/elitea_core/team_import_setup/prompt_lib/{projectID}", handler.TeamImportSetupPlan)
	return env
}

// setupDocument is a lead that holds the implementer as a sub-agent, and an
// implementer that holds a GitHub toolkit: one delegation with one toolkit.
func setupDocument(extraTeam map[string]any, setup map[string]any, runCap int, targets ...string) map[string]any {
	team := map[string]any{"name": "Dev team", "lead": "md-lead", "members": []string{"md-lead", "md-impl"}}
	for key, value := range extraTeam {
		team[key] = value
	}
	impl := teamAgent("md-impl", "Dev Implementer", map[string]any{"import_uuid": "tool-1", "selected_tools": []string{"get_issue", "create_issue"}})
	if runCap > 0 {
		versions := impl["versions"].([]map[string]any)
		versions[0]["meta"] = map[string]any{"run_caps": map[string]any{"max_tool_calls": runCap}}
	}
	repo := teamToolkit("tool-1")
	if len(targets) > 0 {
		repo["settings"] = map[string]any{"url": "https://example.invalid", "allowed_targets": targets}
	}
	doc := teamDocument(team,
		[]map[string]any{teamAgent("md-lead", "Dev Coordinator", map[string]any{"import_uuid": "nested-1"}), impl},
		[]map[string]any{
			repo,
			{"import_uuid": "nested-1", "name": "Dev Implementer", "type": "application",
				"settings": map[string]any{"import_uuid": "md-impl", "import_version_uuid": "md-impl-v"}},
		})
	if setup != nil {
		doc["setup"] = setup
	}
	return doc
}

func (e *setupEnv) post(t *testing.T, route string, doc map[string]any) (int, map[string]any) {
	t.Helper()
	recorder := teamImportPost(t, e.router, route, doc)
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder.Code, decoded
}

func setupRow(t *testing.T, body map[string]any, list string) map[string]any {
	t.Helper()
	section, _ := body["setup"].(map[string]any)
	rows, _ := section[list].([]any)
	if len(rows) == 0 {
		t.Fatalf("the result has no %s: %v", list, body)
	}
	row, _ := rows[0].(map[string]any)
	return row
}

func TestTeamImportWithoutSetupStillImportsAndApprovesNothing(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	code, body := env.post(t, setupRoute, setupDocument(nil, nil, 0))
	if code != http.StatusCreated {
		t.Fatalf("an old archive: got %d: %v", code, body)
	}
	if len(env.delegations.approved) != 0 {
		t.Fatal("an import that was not asked to approve approved a grant")
	}
	row := setupRow(t, body, "delegations")
	if row["state"] != "pending" || row["reason"] != "not_asked" {
		t.Errorf("delegation = %v, want pending / not_asked", row)
	}
	if setupRow(t, body, "toolkits")["credential_state"] != "missing" {
		t.Error("a toolkit with no credential must be marked missing")
	}
}

// No code path approves a grant without the person's explicit action in the
// import step: whatever the archive declares, and whoever holds the right,
// Approve is not called unless the request's own setup asks for it.
func TestTeamImportNeverApprovesFromTheArchive(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	archive := map[string]any{
		"approve_delegations": true, "approved": true, "delegations": []any{map[string]any{"approved": true}},
		"agents": []any{map[string]any{"import_uuid": "md-impl", "risk_tier": "low", "model_capability": "reasoning"}},
	}
	code, body := env.post(t, setupRoute, setupDocument(map[string]any{"setup": archive}, nil, 0))
	if code != http.StatusCreated {
		t.Fatalf("an archive with setup: got %d: %v", code, body)
	}
	if len(env.delegations.approved) != 0 {
		t.Fatal("an archive approved a grant")
	}
}

func TestTeamImportApprovesOnlyWhenAskedByAPersonWhoHoldsTheRight(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	code, body := env.post(t, setupRoute, setupDocument(nil, map[string]any{"approve_delegations": true}, 0))
	if code != http.StatusCreated {
		t.Fatalf("approve: got %d: %v", code, body)
	}
	if len(env.delegations.approved) != 1 || env.delegations.approved[0] != importLinkPrincipal {
		t.Fatalf("approved by %v, want the importing person once", env.delegations.approved)
	}
	if setupRow(t, body, "delegations")["state"] != "approved" {
		t.Errorf("delegation = %v", setupRow(t, body, "delegations"))
	}
}

func TestTeamImportRefusesAnApprovalFromAMemberWithoutTheRight(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{})
	code, body := env.post(t, setupRoute, setupDocument(nil, map[string]any{"approve_delegations": true}, 0))
	if code != http.StatusForbidden || !strings.Contains(setupJSON(body), "delegation_approval_forbidden") {
		t.Fatalf("approve without the right: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
	if env.delegations.proposed != 0 || len(env.delegations.approved) != 0 {
		t.Error("a refused approval still touched the grants")
	}
	// The same member imports without asking: the grants stay pending and the
	// result says where to review them.
	code, body = env.post(t, setupRoute, setupDocument(nil, nil, 0))
	if code != http.StatusCreated || setupRow(t, body, "delegations")["approver_hint"] != "editor_of_caller" {
		t.Fatalf("import without asking: got %d: %v", code, body)
	}
}

func TestTeamImportUnderTheGovernedProfileRequestsAndDoesNotApprove(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{governed: true}, setupApproveRight)
	code, body := env.post(t, setupRoute, setupDocument(nil, map[string]any{"approve_delegations": true}, 0, "example/repo"))
	if code != http.StatusCreated {
		t.Fatalf("governed: got %d: %v", code, body)
	}
	row := setupRow(t, body, "delegations")
	if len(env.delegations.approved) != 0 || row["state"] != "approval_requested" || row["approver_hint"] != "another_person" {
		t.Errorf("governed delegation = %v, approvals %v", row, env.delegations.approved)
	}
}

func TestTeamImportLeavesAGrantPendingWhenASecondApproverIsRequired(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{secondApprover: true}, setupApproveRight)
	code, body := env.post(t, setupRoute, setupDocument(nil, map[string]any{"approve_delegations": true}, 0))
	row := setupRow(t, body, "delegations")
	if code != http.StatusCreated || len(env.delegations.approved) != 0 || row["reason"] != "second_approver_required" {
		t.Fatalf("second approver: got %d %v, approvals %v", code, row, env.delegations.approved)
	}
}

func TestTeamImportDoesNotProposeAnEdgeWithoutATargetListUnderTheGovernedProfile(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{governed: true}, setupApproveRight)
	code, body := env.post(t, setupRoute, setupDocument(nil, map[string]any{"approve_delegations": true}, 0))
	row := setupRow(t, body, "delegations")
	if code != http.StatusCreated || env.delegations.proposed != 0 || row["reason"] != "target_list_required" {
		t.Fatalf("no target list: got %d %v, proposed %d", code, row, env.delegations.proposed)
	}
}

func TestTeamImportRefusesACredentialThePersonCannotUseAndKeepsNothing(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	setup := map[string]any{"toolkits": []any{map[string]any{"import_uuid": "tool-1",
		"credentials": []any{map[string]any{"field": "github_configuration", "elitea_title": "not-mine", "private": true}}}}}
	code, body := env.post(t, setupRoute, setupDocument(nil, setup, 0))
	if code != http.StatusUnprocessableEntity || !strings.Contains(setupJSON(body), "team_setup_invalid") {
		t.Fatalf("a credential of another person: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
}

func TestTeamImportRefusesAFieldThatIsNoCredentialField(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	setup := map[string]any{"toolkits": []any{map[string]any{"import_uuid": "tool-1",
		"credentials": []any{map[string]any{"field": "url", "elitea_title": "mine", "private": false}}}}}
	if code, body := env.post(t, setupRoute, setupDocument(nil, setup, 0)); code != http.StatusUnprocessableEntity {
		t.Fatalf("a field that holds no credential: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
}

func TestTeamImportBindsAChosenCredentialAndTheDraftSetting(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	setup := map[string]any{"toolkits": []any{map[string]any{"import_uuid": "tool-1", "always_draft": true,
		"credentials": []any{map[string]any{"field": "github_configuration", "elitea_title": "mine", "private": true}}}}}
	code, body := env.post(t, setupRoute, setupDocument(nil, setup, 0))
	if code != http.StatusCreated || setupRow(t, body, "toolkits")["credential_state"] != "bound" {
		t.Fatalf("bind: got %d: %v", code, body)
	}
	var title string
	var draft bool
	if err := env.pool.QueryRow(t.Context(), `SELECT settings->'github_configuration'->>'elitea_title', (settings->>'always_draft_pull_requests')::boolean
		FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'repo toolkit'`).Scan(&title, &draft); err != nil {
		t.Fatalf("read the toolkit: %v", err)
	}
	if title != "mine" || !draft {
		t.Errorf("stored credential %q draft %v, want mine and true", title, draft)
	}
}

func TestTeamImportRefusesATierAboveThePlatformCapForTheAgentsRunCaps(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	setup := map[string]any{"agents": []any{map[string]any{"import_uuid": "md-impl", "risk_tier": "high"}}}
	code, body := env.post(t, setupRoute, setupDocument(nil, setup, 100))
	if code != http.StatusUnprocessableEntity || !strings.Contains(setupJSON(body), "team_setup_invalid") {
		t.Fatalf("a tier whose cap is below the agent's: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
	// At the default tier the same agent is within the cap, and the tier is
	// raised, in the import's transaction, when the person chose it.
	code, body = env.post(t, setupRoute, setupDocument(nil, map[string]any{"agents": []any{map[string]any{"import_uuid": "md-impl", "risk_tier": "high"}}}, 40))
	if code != http.StatusCreated || len(env.tiers.raised) != 1 || env.tiers.raised[0] != agentlifecycle.TierHigh {
		t.Fatalf("a tier within the cap: got %d, raised %v: %v", code, env.tiers.raised, body)
	}
}

func TestTeamImportRefusesAModelTheCatalogueDoesNotHold(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	setup := map[string]any{"agents": []any{map[string]any{"import_uuid": "md-impl",
		"model": map[string]any{"name": "no-such-model", "project_id": "00000000-0000-0000-0000-000000000001"}}}}
	if code, body := env.post(t, setupRoute, setupDocument(nil, setup, 0)); code != http.StatusUnprocessableEntity {
		t.Fatalf("a model of no catalogue: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
}

func TestTeamImportSetupPlanListsTheDelegationWithReadAndWriteApart(t *testing.T) {
	env := newSetupEnv(t, &setupDelegations{}, setupApproveRight)
	code, plan := env.post(t, setupPlanRoute, setupDocument(nil, nil, 0))
	if code != http.StatusOK {
		t.Fatalf("plan: got %d: %v", code, plan)
	}
	delegations, _ := plan["delegations"].([]any)
	if len(delegations) != 1 {
		t.Fatalf("delegations = %v", plan["delegations"])
	}
	toolkits, _ := delegations[0].(map[string]any)["toolkits"].([]any)
	tools, _ := toolkits[0].(map[string]any)["tools"].([]any)
	access := map[string]string{}
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		access[tool["name"].(string)], _ = tool["access"].(string)
	}
	if access["get_issue"] != "read" || access["create_issue"] != "write" {
		t.Errorf("tool access = %v, want get_issue read and create_issue write", access)
	}
	if mode := plan["approval"].(map[string]any)["mode"]; mode != "approve" {
		t.Errorf("approval mode = %v", mode)
	}
	assertNothingImported(t, env.pool)
	// A member without the right sees the checkbox off, and why.
	noRight := newSetupEnv(t, &setupDelegations{})
	_, plan = noRight.post(t, setupPlanRoute, setupDocument(nil, nil, 0))
	if approval := plan["approval"].(map[string]any); approval["mode"] != "none" || approval["reason"] != "no_right" {
		t.Errorf("approval without the right = %v", approval)
	}
}

func setupJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestTeamImportKeepsAModelOfTheCatalogueAndRefusesAnotherName(t *testing.T) {
	env := newSetupEnvWith(t, &setupDelegations{}, func(*pgxpool.Pool) []eliteacore.Option {
		return []eliteacore.Option{eliteacore.WithImportModelCatalog(setupCatalogue{})}
	}, setupApproveRight)
	pick := func(name string) map[string]any {
		return map[string]any{"agents": []any{map[string]any{"import_uuid": "md-impl",
			"model": map[string]any{"name": name, "project_id": projectOf(1).String()}}}}
	}
	if code, body := env.post(t, setupRoute, setupDocument(nil, pick("other"), 0)); code != http.StatusUnprocessableEntity {
		t.Fatalf("a model the catalogue lacks: got %d: %v", code, body)
	}
	assertNothingImported(t, env.pool)
	if code, body := env.post(t, setupRoute, setupDocument(nil, pick("thinker"), 0)); code != http.StatusCreated {
		t.Fatalf("a model of the catalogue: got %d: %v", code, body)
	}
	var model string
	if err := env.pool.QueryRow(t.Context(), `SELECT v.llm_settings->>'model_name' FROM p_00000000000000000000000000000001.application_versions v
		JOIN p_00000000000000000000000000000001.applications a ON a.id = v.application_id WHERE a.name = 'Dev Implementer'`).Scan(&model); err != nil || model != "thinker" {
		t.Fatalf("the agent's model = %q (%v), want thinker", model, err)
	}
}
