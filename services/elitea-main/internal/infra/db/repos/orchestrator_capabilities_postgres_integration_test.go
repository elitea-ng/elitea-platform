package repos

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func seedOrchestratorCapabilitiesPostgresFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	trustedInstr := "trusted foreign instructions"
	trustedSum := sha256.Sum256([]byte(trustedInstr))
	trustedRev := hex.EncodeToString(trustedSum[:])

	_, err := pool.Exec(ctx, tq(`
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.tags (
    id SERIAL PRIMARY KEY,
    name VARCHAR NOT NULL UNIQUE,
    data JSONB
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.applications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(128) NOT NULL,
    description VARCHAR(2304),
    owner_id INTEGER NOT NULL DEFAULT 1,
    shared_owner_id INTEGER,
    shared_id UUID,
    meta JSONB DEFAULT '{}'::jsonb
);
ALTER TABLE p_00000000000000000000000000000001.applications ADD COLUMN IF NOT EXISTS shared_owner_id INTEGER;
ALTER TABLE p_00000000000000000000000000000001.application_versions
    ADD COLUMN IF NOT EXISTS application_id UUID,
    ADD COLUMN IF NOT EXISTS name VARCHAR(128) NOT NULL DEFAULT 'latest',
    ADD COLUMN IF NOT EXISTS status VARCHAR NOT NULL DEFAULT 'draft',
    ADD COLUMN IF NOT EXISTS author_id INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS created_at TIMESTAMP NOT NULL DEFAULT (now() AT TIME ZONE 'UTC'),
    ADD COLUMN IF NOT EXISTS instructions TEXT DEFAULT '',
    ADD COLUMN IF NOT EXISTS conversation_starters JSONB DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS welcome_message TEXT DEFAULT '',
    ADD COLUMN IF NOT EXISTS agent_type VARCHAR NOT NULL DEFAULT 'openai',
    ADD COLUMN IF NOT EXISTS meta JSONB DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS pipeline_settings JSONB DEFAULT '{}'::jsonb;
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.application_variables (
    id SERIAL PRIMARY KEY,
    application_version_id UUID NOT NULL REFERENCES p_00000000000000000000000000000001.application_versions(id) ON DELETE CASCADE,
    name VARCHAR NOT NULL,
    value VARCHAR,
    created_at TIMESTAMP NOT NULL DEFAULT (now() AT TIME ZONE 'UTC'),
    updated_at TIMESTAMP
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.application_version_tag_association (
    version_id UUID REFERENCES p_00000000000000000000000000000001.application_versions(id) ON DELETE CASCADE,
    tag_id INTEGER REFERENCES p_00000000000000000000000000000001.tags(id) ON DELETE CASCADE,
    PRIMARY KEY (version_id, tag_id)
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.skill_version_tag_association (
    version_id UUID REFERENCES p_00000000000000000000000000000001.skill_versions(id) ON DELETE CASCADE,
    tag_id INTEGER REFERENCES p_00000000000000000000000000000001.tags(id) ON DELETE CASCADE,
    PRIMARY KEY (version_id, tag_id)
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.elitea_tools (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    created_at TIMESTAMP NOT NULL DEFAULT (now() AT TIME ZONE 'UTC'),
    updated_at TIMESTAMP,
    type VARCHAR NOT NULL,
    name VARCHAR(128),
    description VARCHAR(1024),
    settings JSONB NOT NULL,
    author_id INTEGER NOT NULL,
    meta JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_tool_mapping (
    id SERIAL PRIMARY KEY,
    tool_id UUID NOT NULL,
    entity_id UUID NOT NULL,
    entity_version_id UUID NOT NULL,
    entity_type VARCHAR NOT NULL,
    selected_tools JSONB
);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_skill_mapping (
    id SERIAL PRIMARY KEY,
    entity_version_id UUID NOT NULL,
    entity_type VARCHAR(50) NOT NULL,
    skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000001.skills(id),
    skill_version_id UUID REFERENCES p_00000000000000000000000000000001.skill_versions(id)
);

INSERT INTO p_00000000000000000000000000000001.tags (id, name) VALUES (1, 'support');
INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at) VALUES
    ('00000000-0000-0000-0000-000000000101', 'Support Agent', 'Handles support tickets', 1, (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000102', 'Triage Pipeline', 'Multi-step triage', 1, (now() AT TIME ZONE 'utc'));
INSERT INTO p_00000000000000000000000000000001.application_versions (
    id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at
) VALUES
    ('00000000-0000-0000-0000-000000000201', '00000000-0000-0000-0000-000000000101', 'latest', 'draft', 11,
     '{"model_name":"gpt-4o"}'::jsonb, 'Be helpful.', 'agent', '{"data_classes":["internal"]}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000202', '00000000-0000-0000-0000-000000000102', 'latest', 'draft', 11,
     '{}'::jsonb, 'state: {topic: str, messages: list}
nodes:
  - id: ask
    type: hitl
', 'pipeline', '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.application_version_tag_association (version_id, tag_id) VALUES ('00000000-0000-0000-0000-000000000201', 1);
INSERT INTO p_00000000000000000000000000000001.application_variables (application_version_id, name, value, created_at)
VALUES ('00000000-0000-0000-0000-000000000201', 'api_key_ref', 'secret-default', now() AT TIME ZONE 'UTC');

INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, author_id, meta, created_at) VALUES
    ('00000000-0000-0000-0000-000000000401', 'github', 'Repo Tools', 'GitHub access', '{"selected_tools":["get_issue"],"token":"redacted-test-credential"}'::jsonb, 11, '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools) VALUES
    ('00000000-0000-0000-0000-000000000401', '00000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000201', 'agent', '["get_issue"]'::jsonb);

INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, created_at) VALUES
    ('00000000-0000-0000-0000-000000000301', 'local-skill', 'Local skill', (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000302', 'foreign-untrusted-skill', 'Foreign untrusted skill', (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000303', 'foreign-trusted-skill', 'Foreign trusted skill', (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000304', 'disabled-skill', 'Hidden from model invocation', (now() AT TIME ZONE 'utc'));
INSERT INTO p_00000000000000000000000000000001.skill_versions (id, skill_id, name, instructions, meta, created_at) VALUES
    ('00000000-0000-0000-0000-000000000311', '00000000-0000-0000-0000-000000000301', 'base', 'local instructions', '{}'::jsonb, (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000312', '00000000-0000-0000-0000-000000000302', 'base', 'untrusted foreign instructions', '{"parent_project_id":"00000000-0000-0000-0000-000000000999"}'::jsonb, (now() AT TIME ZONE 'utc')),
    ('00000000-0000-0000-0000-000000000314', '00000000-0000-0000-0000-000000000304', 'base', 'disabled', '{"disable_model_invocation":true}'::jsonb, (now() AT TIME ZONE 'utc'));
INSERT INTO p_00000000000000000000000000000001.skill_version_tag_association (version_id, tag_id) VALUES ('00000000-0000-0000-0000-000000000311', 1);

INSERT INTO elitea_runtime.input_bundles (
    input_bundle_id, immutable_version, resource_project_id, media_type,
    manifest_digest, manifest_size, manifest_bytes, created_by
) VALUES (
    'bundle-orch-it-1', 'admission:bundle-orch-it-1', '00000000-0000-0000-0000-000000000001', 'application/x-protobuf',
    decode(repeat('61', 32), 'hex'), 1, decode('00', 'hex'), '11'
);
INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state
) VALUES (
    'exec-orch-it-1', 1, 'cmd-orch-it-1', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '11', '11',
    'agent.execute.adhoc.v1', 'v1', 'bundle-orch-it-1',
    decode(repeat('61', 32), 'hex'), 'scope-orch-it-1', 'key-orch-it-1', 'RUNNING', 'RUNNING'
);
INSERT INTO elitea_runtime.execution_root_budgets (
    root_execution_id, project_id, max_tokens, max_cost_micros,
    max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline
) VALUES (
    'exec-orch-it-1', '00000000-0000-0000-0000-000000000001', 100000, 500000, 1, 0, 3, now() + interval '1 hour'
);
INSERT INTO p_00000000000000000000000000000001.delegation_grants (
    id, project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id,
    requested_set, requested_digest, grant_set, digest, state, governed,
    proposed_by, approved_by, approved_at
) VALUES (
    501, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000101', 'sub_agent', '00000000-0000-0000-0000-000000000201',
    '{"toolkits":{"github":["get_issue"]}}'::jsonb, repeat('a', 64),
    '{"toolkits":{"github":["get_issue"]}}'::jsonb, repeat('a', 64),
    'approved', true, 11, 12, now()
);`))
	if err != nil {
		t.Fatalf("seed orchestrator capabilities fixture: %v", err)
	}
	if _, err := pool.Exec(ctx, tq(`
INSERT INTO p_00000000000000000000000000000001.skill_versions (id, skill_id, name, instructions, meta, created_at)
VALUES ('00000000-0000-0000-0000-000000000313', '00000000-0000-0000-0000-000000000303', 'base', $1, '{"parent_project_id":"00000000-0000-0000-0000-000000000999","argument_hint":"target"}'::jsonb, (now() AT TIME ZONE 'utc'))`),
		trustedInstr); err != nil {
		t.Fatalf("seed trusted skill version: %v", err)
	}
	if _, err := pool.Exec(ctx, tq(`
INSERT INTO p_00000000000000000000000000000001.skill_trust (skill_id, revision, publisher_project_id, source)
VALUES ('00000000-0000-0000-0000-000000000303', $1, '00000000-0000-0000-0000-000000000999', 'user')`),
		trustedRev); err != nil {
		t.Fatalf("seed skill trust row: %v", err)
	}
}

func TestPostgresOrchestratorCapabilitiesRepository(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedOrchestratorCapabilitiesPostgresFixture(t, pool)

	repo, err := NewOrchestratorCapabilitiesRepository(pool)
	if err != nil {
		t.Fatalf("NewOrchestratorCapabilitiesRepository: %v", err)
	}
	ctx := t.Context()

	// 1. Stage 1 list without FolderRestrictions (proves real PG pgx OID 25 text encoding + skill_trust join).
	entries, err := repo.ListActorVisibleCapabilities(ctx, pn(1), 11)
	if err != nil {
		t.Fatalf("ListActorVisibleCapabilities: %v", err)
	}
	byKey := map[string]agentexecutionapp.CapabilityEntry{}
	for _, e := range entries {
		byKey[e.Kind+":"+e.Name] = e
	}
	if _, ok := byKey["agent:Support Agent"]; !ok {
		t.Fatalf("missing agent capability in %#v", entries)
	}
	if _, ok := byKey["pipeline:Triage Pipeline"]; !ok {
		t.Fatalf("missing pipeline capability in %#v", entries)
	}
	if tk, ok := byKey["toolkit:Repo Tools"]; !ok || tk.Trust != "not_required" {
		t.Fatalf("unexpected toolkit entry: %#v", tk)
	}
	if sk := byKey["skill:local-skill"]; sk.Trust != "trusted" {
		t.Fatalf("expected local-skill trusted, got %#v", sk)
	}
	if sk := byKey["skill:foreign-untrusted-skill"]; sk.Trust != "untrusted" {
		t.Fatalf("expected foreign-untrusted-skill untrusted, got %#v", sk)
	}
	if sk := byKey["skill:foreign-trusted-skill"]; sk.Trust != "trusted" {
		t.Fatalf("expected foreign-trusted-skill trusted, got %#v", sk)
	}
	if _, hidden := byKey["skill:disabled-skill"]; hidden {
		t.Fatalf("disable_model_invocation skill must be excluded from Stage 1 index")
	}

	// 2. Stage 2 DescribeCapability across agent, pipeline, skill, toolkit, and missing/wrong-kind.
	agentDesc, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "agent", ID: on(101),
	})
	if err != nil || agentDesc.Kind != "agent" || !strings.Contains(string(agentDesc.SpecJSON), `"api_key_ref"`) || strings.Contains(string(agentDesc.SpecJSON), "secret-default") {
		t.Fatalf("unexpected agent DescribeCapability: out=%+v spec=%s err=%v", agentDesc, string(agentDesc.SpecJSON), err)
	}
	pipeDesc, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "pipeline", ID: on(102),
	})
	if err != nil || !strings.Contains(string(pipeDesc.SpecJSON), `"has_hitl":true`) {
		t.Fatalf("unexpected pipeline DescribeCapability: out=%+v spec=%s err=%v", pipeDesc, string(pipeDesc.SpecJSON), err)
	}
	skillUntrusted, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "skill", ID: on(302),
	})
	if err != nil || skillUntrusted.Trust != "untrusted" {
		t.Fatalf("expected untrusted foreign skill describe, got out=%+v err=%v", skillUntrusted, err)
	}
	skillTrusted, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "skill", ID: on(303),
	})
	if err != nil || skillTrusted.Trust != "trusted" {
		t.Fatalf("expected trusted foreign skill describe, got out=%+v err=%v", skillTrusted, err)
	}
	toolkitDesc, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "toolkit", ID: on(401),
	})
	if err != nil || strings.Contains(string(toolkitDesc.SpecJSON), "redacted-test-credential") || !strings.Contains(string(toolkitDesc.SpecJSON), `"get_issue"`) {
		t.Fatalf("unexpected toolkit DescribeCapability: spec=%s err=%v", string(toolkitDesc.SpecJSON), err)
	}
	if _, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "pipeline", ID: on(101),
	}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("expected ErrCapabilityNotFound on kind mismatch, got %v", err)
	}

	// 3. Stage 3 AdmitDelegatedLaunch in real PostgreSQL (FOR UPDATE + atomic used_child_spawns + exhaustion).
	admitReq := agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(1),
		ActorUserID:       11,
		ParentExecutionID: "exec-orch-it-1",
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(101),
		CurrentDepth:      0,
	}
	admitted, err := repo.AdmitDelegatedLaunch(ctx, admitReq)
	if err != nil || !admitted.Admitted || len(admitted.FrozenApplicationJSON) == 0 || !strings.Contains(string(admitted.GrantJSON), `"state":"approved"`) {
		t.Fatalf("expected real-PG AdmitDelegatedLaunch admitted with GrantJSON, got out=%+v err=%v", admitted, err)
	}
	var details map[string]any
	if err := json.Unmarshal(admitted.FrozenApplicationJSON, &details); err != nil || details["name"] == "" {
		t.Fatalf("invalid FrozenApplicationJSON: %s err=%v", string(admitted.FrozenApplicationJSON), err)
	}
	var usedSpawns int32
	if err := pool.QueryRow(ctx, `SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets WHERE root_execution_id = 'exec-orch-it-1'`).Scan(&usedSpawns); err != nil || usedSpawns != 1 {
		t.Fatalf("expected used_child_spawns=1 after admission, got %d err=%v", usedSpawns, err)
	}
	exhausted, err := repo.AdmitDelegatedLaunch(ctx, admitReq)
	if err != nil || exhausted.Admitted || exhausted.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded {
		t.Fatalf("expected LaunchRefusalBudgetExceeded on 2nd spawn, got out=%+v err=%v", exhausted, err)
	}

	// 4. Enable FolderRestrictions (proves $2 user_id arg binding alongside $1::text in real PostgreSQL).
	if _, err := pool.Exec(ctx, tq(`
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id INTEGER NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (1, 'skill'), (2, 'application');
INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES
    (1, 1, 'skill', '00000000-0000-0000-0000-000000000301'),
    (2, 2, 'pipeline', '00000000-0000-0000-0000-000000000102');
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES
    (1, 1, 11, 'no_access'),
    (2, 2, 11, 'no_access');`)); err != nil {
		t.Fatalf("seed folder restrictions: %v", err)
	}

	restrictedEntries, err := repo.ListActorVisibleCapabilities(ctx, pn(1), 11)
	if err != nil {
		t.Fatalf("ListActorVisibleCapabilities with FolderRestrictions: %v", err)
	}
	for _, e := range restrictedEntries {
		if (e.Kind == "skill" && e.ID == on(301)) || (e.Kind == "pipeline" && e.ID == on(102)) {
			t.Fatalf("no_access capability %+v leaked to restricted actor 11", e)
		}
	}
	if _, err := repo.DescribeCapability(ctx, agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(1), ActorUserID: 11, Kind: "skill", ID: on(301),
	}); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("expected ErrCapabilityNotFound for hidden skill 301, got %v", err)
	}
	unrestrictedEntries, err := repo.ListActorVisibleCapabilities(ctx, pn(1), 12)
	if err != nil {
		t.Fatalf("ListActorVisibleCapabilities for unrestricted actor 12: %v", err)
	}
	if len(unrestrictedEntries) != len(entries) {
		t.Fatalf("expected actor 12 to see all %d capabilities, got %d", len(entries), len(unrestrictedEntries))
	}
}
