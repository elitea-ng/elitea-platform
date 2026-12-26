package eliteacore_test

// The setup step of a team import with the REAL delegation grant service, its
// store, the callee reader and the lifecycle store behind it, on the
// production migration chain. Stubbed here: the approver's access (a fixed
// resolver that can deny one toolkit by name), the credential resolver, the
// run caps and the model catalogue.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	appgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationgrants"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// realAccess is the approver's access: every toolkit and credential, except
// the toolkit named in deny.
type realAccess struct {
	pool *pgxpool.Pool
	deny string
}

func (a realAccess) AccessFor(context.Context, objectids.ProjectID, objectids.UserID) (dg.Access, error) {
	return a, nil
}

func (a realAccess) HoldsToolkit(key string) bool {
	if a.deny == "" {
		return true
	}
	var name string
	err := a.pool.QueryRow(context.Background(),
		`SELECT name FROM p_00000000000000000000000000000001.elitea_tools WHERE id::text = $1`, strings.TrimPrefix(key, "toolkit:")).Scan(&name)
	return err != nil || name != a.deny
}

func (realAccess) HoldsCredential(string, string) bool { return true }

type noDataClasses struct{}

func (noDataClasses) AgentDataClasses(context.Context, objectids.ProjectID, objectids.ApplicationID) ([]string, error) {
	return nil, nil
}

type realFixture struct {
	env       *setupEnv
	service   *appgrants.Service
	lifecycle *repos.AgentLifecycle
}

func newRealFixture(t *testing.T, governed, second bool, deny string, permissions ...string) *realFixture {
	t.Helper()
	fixture := &realFixture{}
	fixture.env = newSetupEnvWith(t, &setupDelegations{}, func(pool *pgxpool.Pool) []eliteacore.Option {
		lifecycle, err := repos.ComposeAgentLifecycle(pool, nil, nil)
		if err != nil {
			t.Fatalf("lifecycle: %v", err)
		}
		appender, err := securityaudit.NewPostgresAppender("elitea-main-test")
		if err != nil {
			t.Fatalf("appender: %v", err)
		}
		callees, err := repos.NewDelegationCallees(pool, noDataClasses{})
		if err != nil {
			t.Fatalf("callees: %v", err)
		}
		access := realAccess{pool: pool, deny: deny}
		isGoverned := func(context.Context) bool { return governed }
		store, err := repos.NewDelegationGrants(pool, appender, repos.WithDelegationChanges(lifecycle), repos.WithDelegationAccess(access),
			repos.WithDelegationCallees(callees), repos.WithDelegationGoverned(isGoverned))
		if err != nil {
			t.Fatalf("store: %v", err)
		}
		lifecycle.ComposeDelegationApplier(store)
		service, err := appgrants.New(store, callees, lifecycle, access, isGoverned)
		if err != nil {
			t.Fatalf("service: %v", err)
		}
		service.WithSecondApprover(func(context.Context, objectids.ProjectID) bool { return second })
		fixture.service, fixture.lifecycle = service, lifecycle
		return []eliteacore.Option{eliteacore.WithImportDelegations(service), eliteacore.WithImportTierSetter(lifecycle)}
	}, permissions...)
	return fixture
}

// writeToolDocument is the setup document where the implementer's toolkit
// selects one write tool.
func writeToolDocument(setup map[string]any, targets ...string) map[string]any {
	doc := setupDocument(nil, setup, 0, targets...)
	toolkit := doc["toolkits"].([]map[string]any)[0]
	settings := toolkit["settings"].(map[string]any)
	settings["selected_tools"] = []string{"create_issue"}
	return doc
}

func (f *realFixture) grantOf(t *testing.T, body map[string]any) appgrants.View {
	t.Helper()
	row := setupRow(t, body, "delegations")
	caller, ok := objectids.Param[objectids.ApplicationID](row["caller_application_id"].(string))
	if !ok {
		t.Fatalf("caller id of %v", row)
	}
	views, err := f.service.List(t.Context(), projectOf(1), caller, false)
	if err != nil || len(views) != 1 {
		t.Fatalf("grants of the caller: %v %v", views, err)
	}
	return views[0]
}

func toolNamesOf(set dg.GrantSet) string {
	var names []string
	for _, toolkit := range set.Toolkits {
		names = append(names, toolkit.Tools.Names...)
	}
	return strings.Join(names, ",")
}

func TestRealGrantStaysPendingWithTheBoxOffAndListsTheWriteTool(t *testing.T) {
	f := newRealFixture(t, false, false, "", setupApproveRight)
	code, body := f.env.post(t, setupRoute, writeToolDocument(nil))
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	view := f.grantOf(t, body)
	if view.Grant.State != dg.StatePending || view.Grant.ApprovedBy != nil || !strings.Contains(toolNamesOf(view.Grant.RequestedSet), "create_issue") {
		t.Fatalf("grant with the box off: state %s, items %v, requested tools %q", view.Grant.State, view.Items, toolNamesOf(view.Grant.RequestedSet))
	}
}

func TestRealGrantIsApprovedByThePersonWhoTickedTheBox(t *testing.T) {
	f := newRealFixture(t, false, false, "", setupApproveRight)
	code, body := f.env.post(t, setupRoute, writeToolDocument(map[string]any{"approve_delegations": true}))
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	view := f.grantOf(t, body)
	if view.Grant.State != dg.StateApproved || view.Grant.ApprovedBy == nil || *view.Grant.ApprovedBy != importLinkPrincipal ||
		len(view.Items) == 0 || !strings.Contains(toolNamesOf(view.Grant.GrantSet), "create_issue") || len(view.Grant.Omitted) != 0 {
		t.Fatalf("approved grant: state %s approver %v items %v tools %q omitted %v", view.Grant.State, view.Grant.ApprovedBy, view.Items,
			toolNamesOf(view.Grant.GrantSet), view.Grant.Omitted)
	}
	if setupRow(t, body, "delegations")["state"] != "approved" {
		t.Errorf("result row = %v", setupRow(t, body, "delegations"))
	}
}

func TestRealGrantUnderTheGovernedProfileIsRequestedNotApproved(t *testing.T) {
	f := newRealFixture(t, true, false, "", setupApproveRight)
	code, body := f.env.post(t, setupRoute, writeToolDocument(map[string]any{"approve_delegations": true}, "example/repo"))
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	view := f.grantOf(t, body)
	if view.Grant.State != dg.StatePending || !view.Grant.Governed || !view.ChangeRequestID.Valid() || view.Grant.ApprovedBy != nil {
		t.Fatalf("governed grant: state %s governed %v change %v items %v", view.Grant.State, view.Grant.Governed, view.ChangeRequestID, view.Items)
	}
	if setupRow(t, body, "delegations")["state"] != "approval_requested" {
		t.Errorf("result row = %v", setupRow(t, body, "delegations"))
	}
}

func TestRealGrantNeedingASecondApproverStaysPending(t *testing.T) {
	f := newRealFixture(t, false, true, "", setupApproveRight)
	code, body := f.env.post(t, setupRoute, writeToolDocument(map[string]any{"approve_delegations": true}))
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	view := f.grantOf(t, body)
	if view.Grant.State != dg.StatePending || view.Grant.ApprovedBy != nil || setupRow(t, body, "delegations")["reason"] != "second_approver_required" {
		t.Fatalf("second approver: state %s items %v row %v", view.Grant.State, view.Items, setupRow(t, body, "delegations"))
	}
}

func TestRealGrantWithAnItemTheApproverDoesNotHoldIsNotReportedApproved(t *testing.T) {
	f := newRealFixture(t, false, false, "second toolkit", setupApproveRight)
	doc := writeToolDocument(map[string]any{"approve_delegations": true})
	doc["toolkits"] = append(doc["toolkits"].([]map[string]any), map[string]any{
		"import_uuid": "tool-2", "name": "second toolkit", "type": "github", "settings": map[string]any{"url": "https://example.invalid"},
	})
	impl := doc["applications"].([]map[string]any)[1]["versions"].([]map[string]any)[0]
	impl["tools"] = append(impl["tools"].([]map[string]any), map[string]any{"import_uuid": "tool-2"})
	code, body := f.env.post(t, setupRoute, doc)
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	row := setupRow(t, body, "delegations")
	view := f.grantOf(t, body)
	if row["state"] != "pending" || row["reason"] != "items_withheld" || len(view.Grant.Omitted) == 0 || len(view.Grant.GrantSet.Toolkits) != 1 {
		t.Fatalf("withheld item: row %v, omitted %v, covered toolkits %d", row, view.Grant.Omitted, len(view.Grant.GrantSet.Toolkits))
	}
}

func TestRealTierWriteRaisesTheNewAgentsRegistryTier(t *testing.T) {
	f := newRealFixture(t, false, false, "", setupApproveRight)
	setup := map[string]any{"agents": []any{map[string]any{"import_uuid": "md-impl", "risk_tier": "high"}}}
	code, body := f.env.post(t, setupRoute, setupDocument(nil, setup, 40))
	if code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	var tier string
	if err := f.env.pool.QueryRow(t.Context(), `SELECT risk_tier FROM elitea_lifecycle.agent_registry r
		JOIN p_00000000000000000000000000000001.applications a ON a.id = r.application_id WHERE a.name = 'Dev Implementer'`).Scan(&tier); err != nil || tier != "high" {
		t.Fatalf("registry tier = %q (%v), want high", tier, err)
	}
}

func TestPlanShowsTheSettingOfTheFileAndOfTheToolkitThatExists(t *testing.T) {
	f := newRealFixture(t, false, false, "", setupApproveRight, "models.applications.tool.patch", "models.applications.tools.list")
	// The file's own always-draft setting is on and the archive suggests nothing: the step shows on.
	doc := setupDocument(nil, nil, 0)
	doc["toolkits"].([]map[string]any)[0]["settings"].(map[string]any)["always_draft_pull_requests"] = true
	_, plan := f.env.post(t, setupPlanRoute, doc)
	toolkits, _ := plan["toolkits"].([]any)
	if len(toolkits) != 1 || toolkits[0].(map[string]any)["always_draft"] != true {
		t.Fatalf("plan toolkits = %v, want always_draft true", plan["toolkits"])
	}
	// Imported without a setup, the setting stays on.
	if code, body := f.env.post(t, setupRoute, doc); code != http.StatusCreated {
		t.Fatalf("import: %d %v", code, body)
	}
	var draft bool
	if err := f.env.pool.QueryRow(t.Context(), `SELECT COALESCE((settings->>'always_draft_pull_requests')::boolean, false)
		FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'repo toolkit'`).Scan(&draft); err != nil || !draft {
		t.Fatalf("stored always-draft = %v (%v), want true", draft, err)
	}
}

func TestPlanReadsTheToolsOfAReusedToolkitAsItExists(t *testing.T) {
	f := newRealFixture(t, false, false, "", setupApproveRight, "models.applications.tool.patch", "models.applications.tools.list")
	// An existing toolkit with the file's name and type, selecting one read tool.
	var id string
	if err := f.env.pool.QueryRow(t.Context(), `INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
		VALUES ('repo toolkit', 'github', '{"url":"https://example.invalid","selected_tools":["create_issue","get_issue"]}'::jsonb, $1, $2, '', '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`,
		projectOf(1), importLinkPrincipal).Scan(&id); err != nil {
		t.Fatalf("seed the toolkit: %v", err)
	}
	doc := setupDocument(nil, nil, 0)
	toolkit := doc["toolkits"].([]map[string]any)[0]
	toolkit["entity"] = "toolkits"
	toolkit["settings"].(map[string]any)["selected_tools"] = []string{"create_issue"}
	toolkit["use_existing_toolkit_id"] = id
	code, plan := f.env.post(t, setupPlanRoute, doc)
	if code != http.StatusOK {
		t.Fatalf("plan: %d %v", code, plan)
	}
	delegations, _ := plan["delegations"].([]any)
	tools, _ := delegations[0].(map[string]any)["toolkits"].([]any)[0].(map[string]any)["tools"].([]any)
	names := map[string]string{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		names[tool["name"].(string)], _ = tool["access"].(string)
	}
	if names["get_issue"] != "read" || names["create_issue"] == "" {
		t.Fatalf("tools shown = %v, want the existing toolkit's own tools, get_issue included", names)
	}
}
