package guidswitch_test

// The configurations, tags, memory entries, triggers and rules of the upgrade
// (epic #4672, story #4681). A database of the real migrations is seeded with
// rows that name them, the switch runs, and the rows are read back.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The GUIDs of the configurations go down while the numbers go up, so an order
// by GUID would give the wrong first one.
const configurationRows = `
INSERT INTO p_1.configuration (id, uuid, project_id, elitea_title, type, section, data, meta, shared, status_ok, source) VALUES
  (7, 'f0000000-0000-4000-8000-000000000007', 1, 'first', 'pgvector', 'vectorstorage', '{}', '{}', false, true, 'user'),
  (8, 'c0000000-0000-4000-8000-000000000008', 1, 'second', 'pgvector', 'vectorstorage', '{}', '{}', false, true, 'user'),
  (9, 'a0000000-0000-4000-8000-000000000009', 1, 'third', 'pgvector', 'vectorstorage', '{}', '{}', false, true, 'user');
INSERT INTO p_2.configuration (id, uuid, project_id, elitea_title, type, section, data, meta, shared, status_ok, source) VALUES
  (7, 'b0000000-0000-4000-8000-000000000007', 2, 'of project 2', 'github', 'credentials', '{}', '{}', false, true, 'user');

INSERT INTO p_1.tags (name) VALUES ('red'), ('blue');
INSERT INTO p_1.application_version_tag_association (version_id, tag_id) VALUES (1, 2);

INSERT INTO p_1.personal_memory_entries (user_id, content) VALUES (1, 'one'), (1, 'two');
INSERT INTO p_1.agent_memory_entries (application_id, kind, content, status, written_by_kind) VALUES
  (1, 'fact', 'active', 'active', 'agent'), (1, 'fact', 'archived', 'archived', 'agent');
INSERT INTO p_1.agent_memory_entry_versions (entry_id, version, content, kind, status, pinned, written_by_kind)
  VALUES (1, 1, 'active', 'fact', 'active', false, 'agent') ON CONFLICT DO NOTHING;

INSERT INTO p_1.project_folders (entity_kind, name, created_by) VALUES ('agent', 'f1', 1);
INSERT INTO p_1.project_folder_items (entity_kind, entity_id, folder_id) VALUES ('agent', 1, 1);
INSERT INTO p_1.index_meta (toolkit_id, name, created_at) VALUES (1, 'idx', now());

INSERT INTO elitea_runtime.http_action_rules (project_id, name, origin, path_template, method, configuration_id, toolkit, tool, created_by, updated_by) VALUES
  (1, 'with', 'https://a.example', '/', 'GET', 8, 't', 'x', 1, 1),
  (1, 'none', 'https://a.example', '/', 'GET', 0, 't', 'x', 1, 1),
  (1, 'gone', 'https://a.example', '/', 'GET', 99, 't', 'x', 1, 1),
  (2, 'other', 'https://a.example', '/', 'GET', 7, 't', 'x', 1, 1);
INSERT INTO elitea_runtime.http_action_rule_audit (rule_id, revision, project_id, actor_id, action, rule_json)
  SELECT id, 1, project_id, 1, 'create', jsonb_build_object('project_id', project_id, 'configuration_id', configuration_id) FROM elitea_runtime.http_action_rules;
INSERT INTO elitea_runtime.db_action_rules (project_id, name, configuration_id, dialect, database_name, created_by, updated_by) VALUES
  (1, 'with', 9, 'postgres', 'd', 1, 1), (1, 'gone', 99, 'postgres', 'd', 1, 1);

INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id, settings) VALUES
  ('wiki', 'wikis_Wikis', 1, 1, '{"code_toolkit": 8, "llm_model": "m"}'),
  ('wiki gone', 'wikis_Wikis', 1, 1, '{"code_toolkit": 99}'),
  ('wiki name', 'wikis_Wikis', 1, 1, '{"code_repository": "acme/repo"}'),
  ('ask', 'wikis_query', 1, 1, '{"wikis_toolkit": "1"}'),
  ('graph', 'inventory', 1, 1, '{"sources": [1, "2", 99], "source_configs": {"1": {"branch": "main"}, "99": {}}}'),
  ('find', 'inventory_search', 1, 1, '{"inventory_toolkit": 2}'),
  ('foreign', 'x', 1, 1, '{"sources": [5], "code_toolkit": 8}');

INSERT INTO elitea_runtime.configuration_lifecycle_outbox
 (event_id, resource_project_id, configuration_uuid, revision, operation, actor_id, sanitized_snapshot, snapshot_digest, state, attempt_count, created_at, last_attempt_at, delivered_at)
SELECT event::uuid, 1, 'c0000000-0000-4000-8000-000000000008', revision, 'configuration_updated', actor, snapshot::json, sha256(convert_to(snapshot, 'UTF8')), state,
       CASE state WHEN 'PENDING' THEN 0 ELSE 1 END, '2026-01-01', CASE state WHEN 'PENDING' THEN NULL ELSE clock_timestamp() END, CASE state WHEN 'DELIVERED' THEN clock_timestamp() END
  FROM (VALUES ('10000000-0000-4000-8000-000000000001', 1, 1, 'PENDING'), ('10000000-0000-4000-8000-000000000002', 2, 1, 'DELIVERED'),
               ('10000000-0000-4000-8000-000000000003', 3, 9999, 'PENDING')) AS e(event, revision, actor, state),
       LATERAL (SELECT '{"schema_version":1,"operation":"configuration_updated","actor_id":' || actor
         || ',"before":{"id":8,"uuid":"c0000000-0000-4000-8000-000000000008","project_id":1,"elitea_title":"a<b","author_id":9999,"data":{"n":1.50}}'
         || ',"after":{"id":8,"uuid":"c0000000-0000-4000-8000-000000000008","project_id":1,"elitea_title":"b","author_id":1,"data":{}}}' AS snapshot) AS s;

INSERT INTO p_1.pipeline_schedules (application_id, version_id, cron, author_id) VALUES (2, 2, '0 0 * * *', 1);
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier, retire_snapshot)
  VALUES (1, 2, 'low', '{"schedules": [1, 99], "triggers": null}');
INSERT INTO p_1.chat_conversations (name, author_id, meta) VALUES
  ('scheduled', 1, '{"schedule_id": "1"}'),
  ('hooked', 1, '{"trigger_id": "aaaaaaaa-0000-4000-8000-000000000001"}');
INSERT INTO p_1.chat_message_group (conversation_id, meta)
  VALUES (1, '{"local_work": {"memories_saved": [2, 99], "memories_saved_total": 2}}');
`

func TestTheConfigurationsAndWhatNamesThemAreGUIDsAfterTheUpgrade(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, `DELETE FROM p_1.configuration`)
	exec(t, pool, configurationRows)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	const first, second, third = "f0000000-0000-4000-8000-000000000007", "c0000000-0000-4000-8000-000000000008", "a0000000-0000-4000-8000-000000000009"
	const ofProject2 = "b0000000-0000-4000-8000-000000000007"
	project1 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`)
	toolkit1, toolkit2 := guid(`SELECT uuid::text FROM p_1.elitea_tools WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.elitea_tools WHERE id = 2`)
	blue := guid(`SELECT uuid::text FROM p_1.tags WHERE name = 'blue'`)
	memory2 := guid(`SELECT uuid::text FROM p_1.personal_memory_entries WHERE content = 'two'`)
	entry := guid(`SELECT uuid::text FROM p_1.agent_memory_entries WHERE content = 'active'`)
	folder := guid(`SELECT uuid::text FROM p_1.project_folders`)
	index := guid(`SELECT uuid::text FROM p_1.index_meta`)
	schedule := guid(`SELECT uuid::text FROM p_1.pipeline_schedules`)
	require.Equal(t, first, guid(`SELECT uuid::text FROM p_1.configuration WHERE type = 'pgvector' ORDER BY id LIMIT 1`))

	runTheSwitch(t, pool, guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{}), guidswitch.RuntimeAfterSteps())

	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	q := func(sql string) string { return strings.ReplaceAll(sql, "$S", pgx.Identifier{p1}.Sanitize()) }

	// The first configuration of a type is the same one before and after.
	require.Equal(t, first, guid(q(`SELECT id::text FROM $S.configuration WHERE type = 'pgvector' ORDER BY seq LIMIT 1`)))
	require.Equal(t, []string{first, second, third}, column(t, pool, q(`SELECT id::text FROM $S.configuration ORDER BY seq`)))
	require.NotEqual(t, first, guid(q(`SELECT id::text FROM $S.configuration WHERE type = 'pgvector' ORDER BY id LIMIT 1`)), "an order by GUID gives another one, which is why nothing reads it")
	exec(t, pool, q(`INSERT INTO $S.configuration (project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
 SELECT project_id, 'new', type, section, data, meta, shared, status_ok, source FROM $S.configuration WHERE id = '`+first+`'`))
	require.Equal(t, "new", guid(q(`SELECT elitea_title FROM $S.configuration ORDER BY seq DESC LIMIT 1`)), "a new configuration is the last one")

	// The rules: the number 7 of two projects is two configurations, 0 is no
	// credential, and a rule whose configuration is gone does not turn into one
	// without a credential.
	require.Equal(t, []string{"none/00000000-0000-0000-0000-000000000000", "other/" + ofProject2, "with/" + second},
		column(t, pool, `SELECT name || '/' || configuration_id::text FROM elitea_runtime.http_action_rules ORDER BY name`))
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.http_action_rule_audit AS a JOIN elitea_runtime.http_action_rules AS r ON r.id = a.rule_id`))
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.http_action_rule_audit`))
	require.Equal(t, "8", guid(`SELECT a.rule_json ->> 'configuration_id' FROM elitea_runtime.http_action_rule_audit AS a JOIN elitea_runtime.http_action_rules AS r ON r.id = a.rule_id WHERE r.name = 'with'`), "the evidence of an old change is not changed")
	require.Equal(t, []string{"with/" + third}, column(t, pool, `SELECT name || '/' || configuration_id::text FROM elitea_runtime.db_action_rules`))

	// The settings of the toolkits that name a configuration or other toolkits.
	settings := func(name string) string {
		return guid(q(`SELECT settings::text FROM $S.elitea_tools WHERE name = $1`), name)
	}
	require.JSONEq(t, fmt.Sprintf(`{"code_toolkit": %q, "llm_model": "m"}`, second), settings("wiki"))
	require.JSONEq(t, `{"code_toolkit": null}`, settings("wiki gone"))
	require.JSONEq(t, `{"code_repository": "acme/repo"}`, settings("wiki name"))
	require.JSONEq(t, fmt.Sprintf(`{"wikis_toolkit": %q}`, toolkit1), settings("ask"))
	require.JSONEq(t, fmt.Sprintf(`{"sources": [%q, %q], "source_configs": {%q: {"branch": "main"}}}`, toolkit1, toolkit2, toolkit1), settings("graph"))
	require.JSONEq(t, fmt.Sprintf(`{"inventory_toolkit": %q}`, toolkit2), settings("find"))
	require.JSONEq(t, `{"sources": [5], "code_toolkit": 8}`, settings("foreign"), "the same keys of another type are its own")

	// The schedules that a retired agent gets back with a reinstatement.
	require.JSONEq(t, fmt.Sprintf(`{"schedules": [%q], "triggers": null}`, schedule), guid(`SELECT retire_snapshot::text FROM elitea_lifecycle.agent_registry WHERE retire_snapshot IS NOT NULL`))

	// A change that no server has handled is readable after the upgrade, one that
	// was handled is history, and one of a person who is gone is given up.
	user1 := guid(`SELECT id::text FROM public.auth_core__user WHERE seq = 1`)
	const open, handled, nobody = "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000003"
	event := func(id string) string {
		return guid(`SELECT sanitized_snapshot::text FROM elitea_runtime.configuration_lifecycle_outbox WHERE event_id = $1::uuid`, id)
	}
	require.JSONEq(t, fmt.Sprintf(`{"schema_version":1,"operation":"configuration_updated","actor_id":%q,
 "before":{"id":%q,"project_id":%q,"elitea_title":"a<b","author_id":null,"data":{"n":1.50}},
 "after":{"id":%q,"project_id":%q,"elitea_title":"b","author_id":%q,"data":{}}}`, user1, second, project1, second, project1, user1), event(open))
	require.Contains(t, event(open), "1.50", "the text of a number does not change")
	require.Contains(t, event(handled), `"id":8,"uuid"`)
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.configuration_lifecycle_outbox WHERE snapshot_digest = sha256(convert_to(sanitized_snapshot::text, 'UTF8'))`))
	require.Equal(t, "DEAD/ACTOR_NOT_FOUND", guid(`SELECT state || '/' || last_error_code FROM elitea_runtime.configuration_lifecycle_outbox WHERE event_id = $1::uuid`, nobody))

	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.configuration_lifecycle_outbox AS event JOIN elitea_audit.guid_number_map AS map ON map.guid = event.actor_id
 WHERE event.event_id = $1::uuid AND map.kind = 'deleted_user' AND map.old_number = 9999`, nobody), "the row still names one person, and the map knows the old number")

	// Tags, memory, folders, indexes and schedules.
	require.Equal(t, blue, guid(q(`SELECT tag_id::text FROM $S.application_version_tag_association`)))
	require.Equal(t, entry, guid(q(`SELECT DISTINCT entry_id::text FROM $S.agent_memory_entry_versions WHERE version = 1 AND status = 'active'`)))
	require.Equal(t, []string{entry}, column(t, pool, `SELECT entry_id::text FROM centry.agent_memory_vector_journal`), "the vector of every active entry is written again under its GUID")
	require.Equal(t, folder, guid(q(`SELECT folder_id::text FROM $S.project_folder_items`)))
	require.Equal(t, index, guid(q(`SELECT id::text FROM $S.index_meta`)))
	require.Equal(t, schedule, guid(q(`SELECT meta ->> 'schedule_id' FROM $S.chat_conversations WHERE name = 'scheduled'`)))
	require.Equal(t, "aaaaaaaa-0000-4000-8000-000000000001", guid(q(`SELECT meta ->> 'trigger_id' FROM $S.chat_conversations WHERE name = 'hooked'`)))
	require.JSONEq(t, fmt.Sprintf(`{"local_work": {"memories_saved": [%q], "memories_saved_total": 2}}`, memory2),
		guid(q(`SELECT meta::text FROM $S.chat_message_group WHERE meta ? 'local_work'`)))

	// The trigger of the memory writes the journal under GUIDs.
	exec(t, pool, q(`UPDATE $S.agent_memory_entries SET content = 'changed' WHERE id = '`+entry+`'`))
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT generation FROM centry.agent_memory_vector_journal WHERE entry_id = $1::uuid`, entry))

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Empty(t, report.Problems)
}
