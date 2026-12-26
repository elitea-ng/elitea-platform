package eliteacore_test

// The review findings of the agent file routes on a real database: what the
// caller may read and write, what an answer shows, the limits of the editor,
// and what runs a version. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	afPermDetails       = "models.applications.application.details"
	afPermVersionRead   = "models.applications.version.details"
	afPermAppCreate     = "models.applications.applications.create"
	afPermAppUpdate     = "models.applications.application.update"
	afPermVersionCreate = "models.applications.versions.create"
	afPermToolCreate    = "models.applications.tools.create"
	afPermToolPatch     = "models.applications.tool.patch"
)

func problemNames(body map[string]any) string {
	var names []string
	items, _ := body["problems"].([]any)
	for _, item := range items {
		for _, name := range item.(map[string]any)["names"].([]any) {
			names = append(names, name.(string))
		}
	}
	return strings.Join(names, ",")
}

// Finding 1: the plan reads stored values, so it needs the read permissions.
func TestAgentFilePlanNeedsTheReadPermissions(t *testing.T) {
	env := newAFEnv(t)
	file := afFile("readable", "Readable", "the stored instructions", "")
	env.mustApply(file, nil)
	for _, permission := range []string{afPermVersionRead, afPermDetails} {
		env.without(permission)
		for route, send := range map[string]func(string, map[string]any) (int, map[string]any){"plan": env.plan, "apply": env.apply} {
			status, body := send(afFile("readable", "Readable", "other", ""), map[string]any{"force": true})
			if status != http.StatusForbidden || body["code"] != "permission_missing" || !strings.Contains(problemNames(body), permission) {
				t.Fatalf("%s without %s: %d %v", route, permission, status, body)
			}
			if strings.Contains(afJSON(body), "the stored instructions") {
				t.Fatalf("%s answered with stored text", route)
			}
		}
	}
}

// Finding 5: each write needs what the editor route of that write needs.
func TestAgentFileWritesNeedTheEditorsPermissions(t *testing.T) {
	env := newAFEnv(t)
	db := dbtest.On(env.pool)
	db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "shared", Type: "github"})
	base := afFile("perm", "Perm", "one", "toolkits:\n  - ref: shared\n")
	env.mustApply(base, nil)
	other := env.mustApply(afFile("plain", "Plain", "x", ""), nil)
	_ = other

	cases := []struct {
		name, missing string
		file          string
		flags         map[string]any
	}{
		{"create an agent", afPermAppCreate, afFile("brand-new", "Brand New", "x", ""), nil},
		{"rename", afPermAppUpdate, afFile("perm", "Perm Renamed", "one", "toolkits:\n  - ref: shared\n"), map[string]any{"force": true}},
		{"new version", afPermVersionCreate, strings.Replace(afFile("perm", "Perm", "one", "toolkits:\n  - ref: shared\n"), "agent_type: agent\n", "agent_type: agent\nversion: second\n", 1), map[string]any{"force": true}},
		{"detach a toolkit", afPermToolPatch, afFile("perm", "Perm", "one", ""), map[string]any{"force": true}},
		{"create a toolkit", afPermToolCreate, afFile("plain", "Plain", "x", "toolkits:\n  - toolkit: fresh\n    type: github\n"), map[string]any{"force": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env.holds = nil
			env.without(c.missing)
			before := env.untouched()
			status, plan := env.plan(c.file, c.flags)
			if status != http.StatusOK || !hasCode(plan, "permission_missing") || !strings.Contains(problemNames(plan), c.missing) {
				t.Fatalf("plan: %d %v", status, plan)
			}
			status, body := env.apply(c.file, c.flags)
			if status != http.StatusForbidden || body["code"] != "permission_missing" {
				t.Fatalf("apply: %d %v", status, body)
			}
			if env.untouched() != before {
				t.Fatal("a refused apply changed the project")
			}
			env.holds = nil
			if status, body := env.plan(c.file, c.flags); status != http.StatusOK || hasCode(body, "permission_missing") {
				t.Fatalf("with every permission: %d %v", status, body)
			}
		})
	}
}

// Finding 2: no variable value, and no text that looks like a credential, in a change.
func TestAgentFileChangesNeverShowAVariableOrACredential(t *testing.T) {
	env := newAFEnv(t)
	file := afFile("quiet", "Quiet", "first", "variables:\n  - name: region\n    value: eu\n")
	applied := env.mustApply(file, nil)
	versionID := afStr(applied, "version_id")
	env.exec(`UPDATE `+afSchema+`.application_variables SET value = 'stored-private-value' WHERE application_version_id = $1`, versionID)
	env.exec(`UPDATE `+afSchema+`.application_versions SET instructions = 'token ghp_abcdefghijklmnopqrstuvwxyz0123456789 kept' WHERE id = $1`, versionID)

	next := afFile("quiet", "Quiet", "second", "variables:\n  - name: region\n    value: file-private-value\n")
	_, plan := env.plan(next, map[string]any{"force": true})
	text := afJSON(plan)
	for _, leak := range []string{"stored-private-value", "file-private-value", "ghp_"} {
		if strings.Contains(text, leak) {
			t.Fatalf("the plan shows %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "(changed)") {
		t.Fatalf("a changed variable is not shown as changed: %s", text)
	}
	body := env.mustApply(next, map[string]any{"force": true})
	if strings.Contains(afJSON(body), "private-value") || strings.Contains(afJSON(body), "ghp_") {
		t.Fatalf("the apply shows a value: %v", body)
	}
	record := env.text(`SELECT apply_record::text FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1 AND origin = 'apply' ORDER BY revision DESC LIMIT 1`, versionID)
	if strings.Contains(record, "private-value") || strings.Contains(record, "ghp_") {
		t.Fatalf("the stored record holds a value: %s", record)
	}
}

type afRunCaps struct{}

func (afRunCaps) Get(context.Context) (platformconfig.RunCaps, error) {
	return platformconfig.RunCaps{Tiers: map[agentlifecycle.Tier]platformconfig.TierRunCaps{
		agentlifecycle.TierLow: {MaxToolCalls: 100}, agentlifecycle.TierMedium: {MaxToolCalls: 300},
	}}, nil
}

type afMediumTier struct{}

func (afMediumTier) AgentRiskTier(context.Context, objectids.ProjectID, objectids.ApplicationID) (string, error) {
	return "medium", nil
}

type afMemoryGate struct{}

func (afMemoryGate) MaxTier(context.Context) (agentlifecycle.Tier, error) {
	return agentlifecycle.TierLow, nil
}
func (afMemoryGate) AgentTier(context.Context, objectids.ProjectID, objectids.ApplicationID) (agentlifecycle.Tier, error) {
	return agentlifecycle.TierMedium, nil
}

// Finding 3: the caps and the memory mode are judged at the agent's real tier.
func TestAgentFileLimitsUseTheRealTier(t *testing.T) {
	checker, err := workerruncaps.NewChecker(afRunCaps{}, afMediumTier{})
	if err != nil {
		t.Fatal(err)
	}
	env := newAFEnv(t, eliteacore.WithRunCapsChecker(checker), eliteacore.WithMemoryAutoGate(afMemoryGate{}))
	caps := "run_caps:\n  max_tool_calls: 250\n"
	// A new agent is low: 250 is above its cap of 100.
	if status, body := env.plan(afFile("capped", "Capped", "x", caps), nil); status != 200 || !hasCode(body, "import_invalid") {
		t.Fatalf("a new agent: %d %v", status, body)
	}
	env.mustApply(afFile("capped", "Capped", "x", "run_caps:\n  max_tool_calls: 50\n"), nil)
	// The agent is medium: 250 is under its cap of 300, and the old check refused it.
	if status, body := env.plan(afFile("capped", "Capped", "y", caps), map[string]any{"force": true}); status != 200 || hasCode(body, "import_invalid") {
		t.Fatalf("an agent at medium: %d %v", status, body)
	}
	over := "run_caps:\n  max_tool_calls: 350\n"
	if status, body := env.plan(afFile("capped", "Capped", "y", over), map[string]any{"force": true}); status != 200 || !hasCode(body, "import_invalid") {
		t.Fatalf("above the cap of medium: %d %v", status, body)
	}
	// memory.write auto is above the limit (low) for a medium agent, not for a new one.
	memory := "memory:\n  enabled: true\n  write: auto\n"
	if status, body := env.plan(afFile("capped", "Capped", "y", memory), map[string]any{"force": true}); status != 200 ||
		firstProblem(body)["path"] != "meta.memory.write" {
		t.Fatalf("memory auto at medium: %d %v", status, body)
	}
	if status, body := env.plan(afFile("memory-new", "Memory New", "y", memory), nil); status != 200 || hasCode(body, "import_invalid") {
		t.Fatalf("memory auto for a new agent: %d %v", status, body)
	}
}

// Findings 4 and 8: absent means empty, create-only keys say so, limits hold.
func TestAgentFileAbsentMeansEmptyAndCreateOnlyKeysAreNamed(t *testing.T) {
	env := newAFEnv(t)
	applied := env.mustApply(afFile("empty", "Empty", "x", ""), nil)
	versionID := afStr(applied, "version_id")
	env.exec(`UPDATE ` + afSchema + `.application_versions SET soul = '{"name": "kept"}'::jsonb, pipeline_settings = '{"layout": {"a": 1}}'::jsonb`)
	file := afFile("empty", "Empty", "x", "evaluation:\n  datasets: []\nmemory_seeds: []\n")
	_, plan := env.plan(file, map[string]any{"force": true})
	paths := map[string]bool{}
	for _, change := range plan["changes"].([]any) {
		paths[change.(map[string]any)["path"].(string)] = true
	}
	for _, prefix := range []string{"soul", "pipeline_settings"} {
		found := false
		for path := range paths {
			found = found || strings.HasPrefix(path, "/"+prefix)
		}
		if !found {
			t.Fatalf("the plan does not clear %s: %v", prefix, paths)
		}
	}
	created := 0
	for _, warning := range plan["warnings"].([]any) {
		if warning.(map[string]any)["code"] == "create_only_ignored" {
			created++
		}
	}
	if created != 2 {
		t.Fatalf("create_only_ignored warnings: %v", plan["warnings"])
	}
	env.mustApply(file, map[string]any{"force": true})
	if env.text(`SELECT soul::text FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) != "" ||
		env.text(`SELECT pipeline_settings::text FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) != "{}" {
		t.Fatal("the apply did not clear what the file leaves out")
	}
	// The plan after the apply agrees: nothing left to change.
	if _, again := env.plan(file, nil); again["action"] != "noop" {
		t.Fatalf("plan after apply: %v", again)
	}
	// Finding 8: the limits of the editor.
	long := strings.Repeat("n", 129)
	if status, body := env.plan(afFile("limits", long, "x", ""), nil); status != 200 || !hasCode(body, "import_invalid") {
		t.Fatalf("a long name: %d %v", status, body)
	}
}

// Finding 9: a variable or a toolkit link changed in the product is drift.
func TestAgentFileDriftSeesVariablesAndToolkitLinks(t *testing.T) {
	env := newAFEnv(t)
	db := dbtest.On(env.pool)
	toolkit := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "linked", Type: "github"})
	file := afFile("companions", "Companions", "x", "variables:\n  - name: a\n    value: one\n")
	applied := env.mustApply(file, nil)
	versionID, appID := afStr(applied, "version_id"), afStr(applied, "application_id")
	if _, plan := env.plan(file, nil); plan["changed_outside_git"] != false {
		t.Fatalf("a fresh apply drifts: %v", plan)
	}
	env.exec(`UPDATE `+afSchema+`.application_variables SET value = 'two' WHERE application_version_id = $1`, versionID)
	_, plan := env.plan(afFile("companions", "Companions", "y", "variables:\n  - name: a\n    value: one\n"), nil)
	if plan["changed_outside_git"] != true || !hasCode(plan, "drift") || !strings.Contains(afJSON(firstProblem(plan)["paths"]), "variables") {
		t.Fatalf("a variable edit is not drift: %v", plan)
	}
	env.mustApply(file, map[string]any{"force": true})
	env.exec(`INSERT INTO `+afSchema+`.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at) VALUES ($1, $2, 'agent', $3, '[]'::jsonb, now() AT TIME ZONE 'UTC')`, versionID, appID, toolkit)
	_, plan = env.plan(afFile("companions", "Companions", "y", "variables:\n  - name: a\n    value: one\n"), nil)
	if !hasCode(plan, "drift") || !strings.Contains(afJSON(firstProblem(plan)["paths"]), "toolkits") {
		t.Fatalf("a toolkit link is not drift: %v", plan)
	}
}

// Finding 10: two blocks that make one toolkit.
func TestAgentFileTwoBlocksOfOneNewToolkit(t *testing.T) {
	env := newAFEnv(t)
	block := "  - toolkit: twin\n    type: github\n    settings:\n      url: https://a.invalid\n"
	same := afFile("twins", "Twins", "x", "toolkits:\n"+block+block)
	env.mustApply(same, nil)
	if env.count(`SELECT count(*) FROM `+afSchema+`.elitea_tools WHERE name = 'twin'`) != 1 {
		t.Fatal("two equal blocks made two toolkits")
	}
	block = strings.Replace(block, "twin", "twin-two", 1)
	differ := afFile("twins2", "Twins Two", "x", "toolkits:\n"+block+"  - toolkit: twin-two\n    type: github\n    settings:\n      url: https://b.invalid\n")
	if status, body := env.apply(differ, nil); status != 422 || body["code"] != "import_invalid" {
		t.Fatalf("two different blocks: %d %v", status, body)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.elitea_tools WHERE name = 'twin-two'`) != 0 {
		t.Fatal("a refused apply made a toolkit")
	}
}

// Finding 11: a derived key that now belongs to another agent.
func TestAgentFileDerivedKeyOfAnotherAgentIsRefused(t *testing.T) {
	env := newAFEnv(t)
	env.mustApply(afFile("shared-key", "The Owner", "x", ""), nil)
	derived := afFile("shared-key", "A Different Agent", "x", "key_derived: true\n")
	status, plan := env.plan(derived, nil)
	if status != 200 || !hasCode(plan, "key_conflict") {
		t.Fatalf("plan: %d %v", status, plan)
	}
	if status, body := env.apply(derived, map[string]any{"force": true}); status != 409 || body["code"] != "key_conflict" {
		t.Fatalf("apply: %d %v", status, body)
	}
	if env.text(`SELECT name FROM `+afSchema+`.applications WHERE "key" = 'shared-key'`) != "The Owner" {
		t.Fatal("the other agent was overwritten")
	}
	// The same agent under its own name: a warning, no refusal.
	_, plan = env.plan(afFile("shared-key", "The Owner", "x", "key_derived: true\n"), nil)
	found := false
	for _, warning := range plan["warnings"].([]any) {
		found = found || warning.(map[string]any)["code"] == "key_derived"
	}
	if !found || hasCode(plan, "key_conflict") {
		t.Fatalf("plan: %v", plan)
	}
}

// Finding 12: the webhook of an agent that attaches this one.
func TestAgentFileBindingsOfAnAttachingAgent(t *testing.T) {
	env := newAFEnv(t)
	a := env.mustApply(afFile("inner", "Inner", "x", ""), nil)
	b := env.mustApply(afFile("outer", "Outer", "x", ""), nil)
	var toolID string
	if err := env.pool.QueryRow(context.Background(), `INSERT INTO `+afSchema+`.elitea_tools (name, type, settings, owner_id, author_id, description, created_at)
		VALUES ('Inner', 'application', jsonb_build_object('application_id', $1::text, 'application_version_id', $2::text), $3, $4, '', now() AT TIME ZONE 'UTC') RETURNING id::text`,
		afStr(a, "application_id"), afStr(a, "version_id"), afProject, importLinkPrincipal).Scan(&toolID); err != nil {
		t.Fatal(err)
	}
	env.exec(`INSERT INTO `+afSchema+`.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at) VALUES ($1, $2, 'agent', $3::uuid, '[]'::jsonb, now() AT TIME ZONE 'UTC')`,
		afStr(b, "version_id"), afStr(b, "application_id"), toolID)
	env.exec(`INSERT INTO `+afSchema+`.inbound_webhooks
		(id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by, state)
		VALUES (gen_random_uuid(), 'outer hook', $1, $2, 'agent', $3, 's', decode(repeat('ab', 32), 'hex'), $3, 'active')`,
		afStr(b, "application_id"), afStr(b, "version_id"), importLinkPrincipal)
	status, body := env.apply(afFile("inner", "Inner", "changed", ""), map[string]any{"force": true})
	if status != 409 || body["code"] != "live_binding" {
		t.Fatalf("apply: %d %v", status, body)
	}
	if !strings.Contains(afJSON(firstProblem(body)["bindings"]), `"via":"Outer"`) {
		t.Fatalf("the binding does not name the attaching agent: %v", firstProblem(body))
	}
	if env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, afStr(a, "version_id")) != "x" {
		t.Fatal("a refused apply wrote the draft")
	}
}

// Finding 14: the registry row, and updated_at moves with a draft write.
func TestAgentFileCreateMakesTheRegistryRowAndAWriteTouchesTheAgent(t *testing.T) {
	env := newAFEnv(t)
	applied := env.mustApply(afFile("registry", "Registry", "x", ""), nil)
	appID := afStr(applied, "application_id")
	if env.count(`SELECT count(*) FROM elitea_lifecycle.agent_registry WHERE application_id = $1 AND risk_tier = 'low'`, appID) != 1 {
		t.Fatal("create made no registry row")
	}
	env.exec(`UPDATE `+afSchema+`.applications SET updated_at = '2020-01-01' WHERE id = $1`, appID)
	env.mustApply(afFile("registry", "Registry", "y", ""), map[string]any{"force": true})
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications WHERE id = $1 AND updated_at > '2021-01-01'`, appID) != 1 {
		t.Fatal("a draft write did not touch updated_at")
	}
}

// Finding 6: the definition checks of the editor's save.
func TestAgentFileDefinitionChecksOfTheEditor(t *testing.T) {
	env := newAFEnv(t)
	flow := "---\nschema: elitea.agent/v1\nkey: web-flow\nname: Web Flow\nagent_type: pipeline\nentry_point: call\nnodes:\n  - id: call\n    type: http\n    operation: no_such_rule\n---\n"
	if status, body := env.apply(flow, nil); status != 422 || body["code"] != "import_invalid" {
		t.Fatalf("an http node of a missing rule: %d %v", status, body)
	}
	env.mustApply(afFile("market", "Market", "x", ""), nil)
	env.exec(`UPDATE ` + afSchema + `.application_versions SET meta = jsonb_set(COALESCE(meta, '{}'::jsonb), '{origin_kind}', '"installed"')`)
	status, body := env.apply(afFile("market", "Market", "y", ""), map[string]any{"force": true})
	if status != 409 || body["code"] != "installed_agent" {
		t.Fatalf("an installed agent: %d %v", status, body)
	}
}
