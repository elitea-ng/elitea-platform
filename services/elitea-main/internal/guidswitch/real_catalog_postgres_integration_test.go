package guidswitch_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// TestCheckReadsTheRealListOnTheRealSchema reads the checked-in list against a
// database that the migrations built. The check changes nothing, and what it
// reports is what stands between this command and a run on a real database.
func TestCheckReadsTheRealListOnTheRealSchema(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, pool, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []int64{1, 2} {
		require.NoError(t, runner.ApplyTenantProject(ctx, strconv.FormatInt(id, 10)))
	}
	before, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems, "every moving column is settled, or deferred with its reason")
	require.Equal(t, 2, report.Projects)
	require.Greater(t, report.Moving, 400)
	for _, problem := range report.Problems {
		t.Logf("problem: %s: %s", problem.Column, problem.Problem)
	}
	for _, d := range report.Deferred {
		t.Logf("deferred: %s: %s", d.Column, d.Problem)
	}
	t.Logf("moving %d, problems %d, deferred %d", report.Moving, len(report.Problems), len(report.Deferred))
	for _, p := range report.Problems {
		require.NotContains(t, p.Problem, "not in the database", "the list names a column the schema does not have: %s", p.Column)
		require.NotContains(t, p.Problem, "the type is", "the list gives another type than the schema has: %s", p.Column)
	}

	after, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, before, after, "the check changed the catalog")
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`))
}

func realDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, pool, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []int64{1, 2} {
		require.NoError(t, runner.ApplyTenantProject(ctx, strconv.FormatInt(id, 10)))
	}
	// The people that the rows of the tests name: a number without a person is emptied.
	exec(t, pool, `INSERT INTO public.auth_core__user (id, email, name) VALUES (1, 'one@example.test', 'one'), (2, 'two@example.test', 'two') ON CONFLICT (id) DO NOTHING`)
	return pool
}

// realRows puts rows into the tables that the hard cases of the switch live in:
// the same number in two projects, a number without an object, a row whose
// project comes from another table, and a key that names a kind of object.
const realRows = `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1), ('a2', 1);
INSERT INTO p_2.applications (name, owner_id) VALUES ('b1', 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1), (2, 'v2', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1), ('t2', 'x', 1, 1);
INSERT INTO p_2.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1);
INSERT INTO p_1.chat_conversations (name, author_id) VALUES ('c1', 1);
INSERT INTO p_1.skills (name, description, owner_id, author_id) VALUES ('s1', 'd', 1, 1);
INSERT INTO p_1.social_pins (entity_name, entity_id, user_id) VALUES ('application', 2, 1), ('toolkit', 1, 1), ('configuration', 5, 1), ('application', 99, 1);
INSERT INTO p_1.configuration (id, uuid, project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
  VALUES (5, 'c0000000-0000-4000-8000-000000000005', 1, 'cfg5', 'x', 'x', '{}', '{}', false, true, 'x'),
         (3, 'c0000000-0000-4000-8000-000000000003', 1, 'cfg3', 'x', 'x', '{}', '{}', false, true, 'x');
INSERT INTO p_1.social_likes (entity_name, entity_id, user_id) VALUES ('application', 1, 1);
INSERT INTO p_1.project_entity_pins (user_id, entity_kind, entity_id) VALUES (1, 'skill', 1), (1, 'agent', 99);
INSERT INTO p_1.chat_participants (entity_name, entity_meta) VALUES
  ('application', '{"id": 1, "project_id": 2}'), ('user', '{"id": 2}');
INSERT INTO centry.social_pins (entity, user_id, entity_id, project_id) VALUES
  ('application', 1, 2, 1), ('conversation', 1, 1, 1), ('configuration', 1, 3, 1);
INSERT INTO centry.platform_config (section, key, value) VALUES
  ('support_assistant', 'support_agent_project_id', '2'),
  ('support_assistant', 'support_agent_id', '1'),
  ('governance', 'scope_project_ids', '[1]'),
  ('governance', 'scope_agent_ids', '[2, 99]'),
  ('agent_publishing', 'publish_whitelist_project_ids', '[2, 99, 1]'),
  ('skill_publishing', 'skill_publish_whitelist_project_ids', '[1]'),
  ('skill_publishing', 'trusted_skill_publisher_project_ids', '[99]'),
  ('support_assistant', 'support_project_id', '2');
INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) VALUES (2, 'team-p2', 1);
INSERT INTO gateway.governance_config (type, name, data) VALUES
  ('rate_limit', 'one-project', '{"scope": {"project_ids": [2], "agent_ids": [1, 99], "team_ids": [1]}}'),
  ('rate_limit', 'two-projects', '{"scope": {"project_ids": [1, 2], "agent_ids": [1]}}'),
  ('rate_limit', 'by-hand', '{"project_ids": [2], "agent_ids": [1], "team_ids": [1]}');
INSERT INTO public.pipeline_runs (execution_id, project_id, application_id, version_id, conversation_uuid, origin) VALUES
  ('run-p1', '1', 2, 2, 'c', 'Webhook'), ('run-p2', '2', 1, 1, 'c', 'Schedule'), ('run-gone', '1', 77, 77, 'c', 'Webhook');
INSERT INTO elitea_lifecycle.release_gates (tenant_project_id, application_id, kind, candidate_version_id) VALUES (2, 1, 'change', 1);
INSERT INTO elitea_lifecycle.release_gate_runs (gate_id, dataset_id, role, application_version_id, eval_run_id) VALUES (1, 1, 'candidate', 1, 1);
INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
  VALUES ('bundle', '1', 'application/x-protobuf', 2, decode(repeat('00', 32), 'hex'), 1, '\x00', 'u');
INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
  VALUES ('bundle', 'e', '1', 'request', 'application/json', decode(repeat('00', 32), 'hex'), 1, 'inline', 'internal', 'agent', '\x00');
INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, memory_toolkit_ids)
  VALUES ('exec-1', 1, 'cmd', '1', 2, 1, '1', 'p', 'agent.execute.application.v1', '1', 'bundle', decode(repeat('00', 32), 'hex'), '2/1/1', 'k', '{1}');
INSERT INTO elitea_runtime.agent_execution_jobs (execution_id, generation, capability_id, input_bundle_id, request_entry_id, client_stream_id, client_message_id, client_execution_generation, sio_event, application_id)
  SELECT 'exec-1', 1, 'agent.execute.application.v1', 'bundle', 'e', 's', 'm', '1', 'chat_predict', 1
   WHERE EXISTS (SELECT 1);
-- Inbound webhooks (ADR-0069): the same number in two projects, a webhook of a version that is gone,
-- the directory that says which project owns each, and the notice of a suspended webhook.
INSERT INTO p_1.inbound_webhooks (id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by) VALUES
  ('aaaaaaaa-0000-4000-8000-000000000001', 'live', 2, 2, 'agent', 1, 'n1', decode(repeat('00', 32), 'hex'), 1),
  ('aaaaaaaa-0000-4000-8000-000000000003', 'gone', 77, 77, 'agent', 1, 'n3', decode(repeat('00', 32), 'hex'), 1);
INSERT INTO p_2.inbound_webhooks (id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by) VALUES
  ('aaaaaaaa-0000-4000-8000-000000000002', 'other', 1, 1, 'agent', 1, 'n2', decode(repeat('00', 32), 'hex'), 1);
INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES
  ('aaaaaaaa-0000-4000-8000-000000000001', 1), ('aaaaaaaa-0000-4000-8000-000000000002', 2), ('aaaaaaaa-0000-4000-8000-000000000003', 1);
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type)
  VALUES (gen_random_uuid(), false, 1, 1, '{"webhook_id": "aaaaaaaa-0000-4000-8000-000000000001", "application_id": 2, "version_id": 2, "reason": "owner_access"}', 'inbound_webhook_suspended');
-- The row ids of the vault, and the keys of the credential evidence.
INSERT INTO public.auth_core__token (id, uuid, name) VALUES (15, gen_random_uuid()::text, 'pat15');
INSERT INTO centry.secrets_key (id, data) VALUES ('project-1', '\x01'), ('project-2', '\x02'), ('admin', '\x03'), ('project-99', '\x04');
INSERT INTO centry.secrets_data (id, data) VALUES ('project-1', '\x11'), ('project-2', '\x12'), ('admin', '\x13'), ('project-99', '\x14');
INSERT INTO elitea_identity.credential_last_use (kind, credential_id, project_id, last_used_at) VALUES
  ('toolkit_secret', '1:API_KEY', 1, now()),
  ('toolkit_secret', '99:GONE', NULL, now()),
  ('pat', '15', NULL, now()),
  ('credential_grant', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/1/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02', 1, now()),
  ('credential_grant', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/55/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02', 1, now()),
  ('credential_grant', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/1/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e03', NULL, now()),
  ('credential_grant', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/1/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e04', NULL, now());
INSERT INTO elitea_identity.credential_review_state (kind, credential_id, project_id, owner_id) VALUES
  ('toolkit_secret', '2:TOKEN', 2, 1),
  ('pat', '15', NULL, 1);
`

func TestSwitchConvertsADatabaseOfTheRealMigrations(t *testing.T) {
	pool := realDatabase(t)
	fresh := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	// One grant, whose evidence row names no project. Its binding and reference
	// are not seeded, so the two foreign keys that point at them are dropped in
	// this throwaway database.
	const dropGrantKeys = `
ALTER TABLE elitea_identity.credential_use_grants
  DROP CONSTRAINT credential_use_grants_binding_same_tenant,
  DROP CONSTRAINT credential_use_grants_reference_same_scope`
	exec(t, fresh, dropGrantKeys) // the comparison database has the same shape
	exec(t, pool, dropGrantKeys)
	exec(t, pool, `
INSERT INTO elitea_identity.credential_use_grants (id, tenant_project_id, agent_binding_id, toolkit_id, credential_reference_id, target_binding_id,
    capabilities, operation_scopes, proposed_by, last_transition_by)
VALUES (gen_random_uuid(), 1, '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01', 1, '9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e03', gen_random_uuid(),
    '{use}', '{op}', '1', '1');`)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	project1, project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	app2p1, app1p2 := guid(`SELECT uuid::text FROM p_1.applications WHERE id = 2`), guid(`SELECT uuid::text FROM p_2.applications WHERE id = 1`)
	ver1p2 := guid(`SELECT uuid::text FROM p_2.application_versions WHERE id = 1`)
	tool1p1, skill1p1 := guid(`SELECT uuid::text FROM p_1.elitea_tools WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.skills WHERE id = 1`)
	tool1p2 := guid(`SELECT uuid::text FROM p_2.elitea_tools WHERE id = 1`)
	chat1p1 := guid(`SELECT uuid::text FROM p_1.chat_conversations WHERE id = 1`)

	// The check names what still stands in the way, and nothing else.
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems, "every moving column that is not deferred can be handled")
	require.NotEmpty(t, report.Deferred)
	for _, d := range report.Deferred {
		require.NotEmpty(t, d.Problem)
	}
	deferred := map[string]bool{}
	for _, d := range report.Deferred {
		deferred[d.Column] = true
	}

	const ledgerOfOthers = `SELECT COALESCE(string_agg(DISTINCT target_kind || '/' || target_id, ',' ORDER BY target_kind || '/' || target_id), '') FROM elitea_runtime.schema_migrations WHERE target_kind <> 'tenant'`
	otherLedger := scalar[string](t, pool, ledgerOfOthers)
	require.NotEmpty(t, otherLedger)
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv")}
	// Without a step for the deferred columns the helper tables stay.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))
	require.True(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`), "the map of numbers stays while columns are numbers")
	kept, err := guidswitch.Finished(ctx, pool)
	require.NoError(t, err)
	require.False(t, kept)
	// The steps of the other stories are claimed here, so the run can finish.
	var keys []string
	for name := range deferred {
		keys = append(keys, name)
	}
	options.After = []guidswitch.Step{claimStep{keys: keys}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	// The same number in two projects went to two objects.
	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	p1q := pgx.Identifier{p1}.Sanitize()
	q := func(sql string) string { return strings.ReplaceAll(sql, "$S", p1q) }
	require.Equal(t, app2p1, guid(q(`SELECT id::text FROM $S.applications WHERE name = 'a2'`)))
	require.Equal(t, app2p1, guid(q(`SELECT application_id::text FROM $S.application_versions WHERE name = 'v2'`)))

	const cfg5, cfg3 = "c0000000-0000-4000-8000-000000000005", "c0000000-0000-4000-8000-000000000003"
	// A kind that the row names: the number 2 of an application, the number 1 of a toolkit.
	require.ElementsMatch(t, []string{app2p1, tool1p1, cfg5}, column(t, pool, q(`SELECT entity_id::text FROM $S.social_pins ORDER BY entity_id::text`)), "a pin of a configuration holds the uuid of the configuration; the pin of a missing agent is removed")
	require.Equal(t, 2, scalar[int](t, pool, q(`SELECT count(*) FROM $S.configuration`)), "the configurations are all there")
	require.Equal(t, []string{cfg3, cfg5}, column(t, pool, q(`SELECT id::text FROM $S.configuration ORDER BY seq`)), "the id is the GUID, and seq keeps the order of the numbers")
	require.Equal(t, skill1p1, guid(q(`SELECT entity_id::text FROM $S.project_entity_pins`)))
	require.Equal(t, 1, scalar[int](t, pool, q(`SELECT count(*) FROM $S.project_entity_pins`)))
	// The participant of an agent has the GUID in its metadata; so has the user. Agent 1 exists in both projects: the participant names project 2, so
	// it is the agent 1 of project 2, and not the agent 1 of the project of the chat.
	require.JSONEq(t, fmt.Sprintf(`{"id": %q, "project_id": %q}`, app1p2, project2), guid(q(`SELECT entity_meta::text FROM $S.chat_participants WHERE entity_name = 'application'`)))
	require.JSONEq(t, fmt.Sprintf(`{"id": %q}`, guid(`SELECT id::text FROM public.auth_core__user WHERE seq = 2`)),
		guid(q(`SELECT entity_meta::text FROM $S.chat_participants WHERE entity_name = 'user'`)), "the user of a participant has its GUID")

	// The shared pins: a conversation is a chat.
	require.ElementsMatch(t, []string{app2p1, chat1p1, cfg3}, column(t, pool, `SELECT entity_id::text FROM centry.social_pins ORDER BY entity_id::text`), "a pin of a configuration holds its uuid")

	// The project of a row that has no project column.
	require.Equal(t, ver1p2, guid(`SELECT application_version_id::text FROM elitea_lifecycle.release_gate_runs`), "the gate is in project 2")
	require.ElementsMatch(t, []string{app2p1, app1p2}, column(t, pool, `SELECT application_id::text FROM public.pipeline_runs ORDER BY execution_id`), "the run of a missing agent is removed")
	require.Equal(t, app1p2, guid(`SELECT application_id::text FROM elitea_runtime.agent_execution_jobs`), "the toolkits and agents of a run are in its resource project")
	require.Equal(t, tool1p2, guid(`SELECT memory_toolkit_ids[1]::text FROM elitea_runtime.execution_jobs`), "the toolkit is in the resource project, and not in the project of the projection")
	require.Equal(t, project2, guid(`SELECT resource_project_id::text FROM elitea_runtime.execution_jobs`))
	require.Equal(t, project1, guid(`SELECT project_id FROM public.pipeline_runs WHERE execution_id = 'run-p1'`))

	// Inbound webhooks: the same number in two projects went to two objects, the
	// directory names the project by its GUID, and a webhook of a version that is
	// gone leaves no directory row behind (the boot check refuses one).
	ver2p1 := guid(q(`SELECT id::text FROM $S.application_versions WHERE name = 'v2'`))
	require.Equal(t, app2p1+"/"+ver2p1, guid(q(`SELECT application_id::text || '/' || version_id::text FROM $S.inbound_webhooks WHERE name = 'live'`)))
	p2, err := tenantschema.GUIDName(project2)
	require.NoError(t, err)
	require.Equal(t, app1p2+"/"+ver1p2, guid(`SELECT application_id::text || '/' || version_id::text FROM `+pgx.Identifier{p2}.Sanitize()+`.inbound_webhooks WHERE name = 'other'`))
	require.Zero(t, scalar[int](t, pool, q(`SELECT count(*) FROM $S.inbound_webhooks WHERE name = 'gone'`)), "a webhook of a version that is gone is removed")
	require.ElementsMatch(t, []string{"aaaaaaaa-0000-4000-8000-000000000001/" + project1, "aaaaaaaa-0000-4000-8000-000000000002/" + project2},
		column(t, pool, `SELECT webhook_id::text || '/' || project_id::text FROM elitea_runtime.inbound_webhook_directory`), "the directory row of a removed webhook goes with it")
	require.JSONEq(t, fmt.Sprintf(`{"webhook_id": "aaaaaaaa-0000-4000-8000-000000000001", "application_id": %q, "version_id": %q, "reason": "owner_access"}`, app2p1, ver2p1),
		guid(`SELECT meta::text FROM centry.notifications WHERE event_type = 'inbound_webhook_suspended'`))

	// JSON in a key row: the project of the agent comes from the same section.
	require.JSONEq(t, fmt.Sprintf(`%q`, app1p2), guid(`SELECT value::text FROM centry.platform_config WHERE key = 'support_agent_id'`))
	require.JSONEq(t, fmt.Sprintf(`%q`, project2), guid(`SELECT value::text FROM centry.platform_config WHERE key = 'support_agent_project_id'`))
	require.JSONEq(t, fmt.Sprintf(`[%q]`, app2p1), guid(`SELECT value::text FROM centry.platform_config WHERE key = 'scope_agent_ids'`), "agent 99 of project 1 does not exist")

	// The row ids of the vault and the keys of the credential evidence name the
	// project by its GUID. The platform vault and a personal token keep their id,
	// and the rows of a project that is gone are removed.
	require.ElementsMatch(t, []string{"project-" + project1, "project-" + project2, "admin"}, column(t, pool, `SELECT id FROM centry.secrets_key`))
	require.ElementsMatch(t, []string{"project-" + project1, "project-" + project2, "admin"}, column(t, pool, `SELECT id FROM centry.secrets_data`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.secrets_data WHERE id = $1 AND data = '\x11'`, "project-"+project1))
	// The credential of a personal token is named by the GUID of the token.
	token15 := guid(`SELECT id::text FROM public.auth_core__token WHERE seq = 15`)
	require.ElementsMatch(t, []string{project1 + ":API_KEY", token15,
		"0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/" + tool1p1 + "/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02",
		"0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/" + tool1p1 + "/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e03"},
		column(t, pool, `SELECT credential_id FROM elitea_identity.credential_last_use`),
		"a key of a project or a toolkit that is gone is removed; a grant key with no project in its row is read in the project of the grant")
	require.ElementsMatch(t, []string{project2 + ":TOKEN", token15}, column(t, pool, `SELECT credential_id FROM elitea_identity.credential_review_state`))

	// A key of the ledger that names a project.
	require.Positive(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1`, project2))
	require.Equal(t, otherLedger, scalar[string](t, pool, ledgerOfOthers), "the history of the shared part keeps its name")
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_id ~ '^[0-9]+$'`))

	// An insert that leaves a moved column out still gets the empty value.
	const defaultOf = `SELECT COALESCE((SELECT pg_get_expr(d.adbin, d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
 WHERE a.attrelid = $1::regclass AND a.attname = $2), '')`
	const none = `'00000000-0000-0000-0000-000000000000'::uuid`
	require.Equal(t, `'{}'::uuid[]`, scalar[string](t, pool, defaultOf, "elitea_runtime.execution_jobs", "memory_toolkit_ids"))
	require.Equal(t, `'{}'::uuid[]`, scalar[string](t, pool, defaultOf, "elitea_runtime.vector_claim_tokens", "memory_toolkit_ids"))
	require.Equal(t, none, scalar[string](t, pool, defaultOf, "elitea_runtime.credential_would_deny", "toolkit_id"))
	require.Equal(t, none, scalar[string](t, pool, defaultOf, "elitea_runtime.credential_would_deny", "application_version_id"))

	// The catalog is a fresh install after the changes that the list allows, and
	// what differs is only what the report called deferred.
	have, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	want, err := guidswitch.ReadSignature(ctx, fresh)
	require.NoError(t, err)
	differences, err := guidswitch.Compare(have, want, platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, d := range differences {
		key, _, _ := strings.Cut(d, ": ")
		require.Truef(t, strings.HasPrefix(d, "column "), "only a column can differ: %s", d)
		// The difference names "schema.table.column"; a deferred key is
		// "<scope> <table>.<column>[ <path>]". Compare the exact table and column.
		wanted := strings.TrimPrefix(key, "column ")
		found := false
		for name := range deferred {
			_, rest, _ := strings.Cut(name, " ")
			rest, _, _ = strings.Cut(rest, " ")
			if rest == wanted || strings.HasSuffix(wanted, "."+rest) {
				found = true
			}
		}
		require.Truef(t, found, "a difference that the check did not call deferred: %s", d)
	}

	// The helper tables are gone, the record that the switch finished stays, and
	// a second run has nothing to do.
	for _, name := range []string{"guid_map", "saved", "scope_snapshot"} {
		require.False(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.' || $1) IS NOT NULL`, name))
	}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))
	again, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, again.Finished)

	// The file of old numbers has every object, and its SHA-256 is the file's.
	raw, err := os.ReadFile(options.MappingFile)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	require.Equal(t, strings.Join(guidswitch.MappingHeader, ","), lines[0])
	require.Contains(t, lines, "agent,1,2,"+app2p1+",,")
	require.Contains(t, lines, "agent,2,1,"+app1p2+",,")
	require.Contains(t, lines, "project,1,1,"+project1+",,")
	sum := sha256.Sum256(raw)
	sumFile, err := os.ReadFile(guidswitch.SumPath(options.MappingFile))
	require.NoError(t, err)
	require.Equal(t, hex.EncodeToString(sum[:])+"  guid-mapping.csv\n", string(sumFile))
}

// column reads one text column of every row.
func column(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql, args...)
	require.NoError(t, err)
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return values
}
