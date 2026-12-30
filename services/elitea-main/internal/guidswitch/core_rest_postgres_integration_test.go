package guidswitch_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The Marketplace (story #4638), the notifications, the keys of toolkits, the
// number 0 in a key, a scope whose project is gone, the children of the code
// platform, and the functions that expect digits: all of them in the database of
// the real migrations.
//
// Project 2 is the public project: it holds the catalogue twins of the listings.
// Project 1 holds the sources and the installs. The number 1 is an agent
// version in both, so a version that is read in the wrong project is found.
const marketplaceRows = `
INSERT INTO p_2.skills (name, description, owner_id, author_id) VALUES ('twin-skill', 'd', 1, 1);
INSERT INTO p_2.skill_versions (skill_id, name, instructions, author_id) VALUES (1, 'base', 'i', 1);
-- The publish writes the source on the twin.
UPDATE p_2.applications SET shared_owner_id = 1, shared_id = 1 WHERE id = 1;
UPDATE p_2.skills SET shared_owner_id = 1, shared_id = 1 WHERE id = 1;
-- realRows already made team 1 (of project 2): these two are teams 2 and 3 of project 1.
INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) VALUES (1, 't1', 1), (1, 't2', 1);

INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES
  ('agent', 1, 1, 1, 'agent listing'),
  ('skill', 1, 1, 1, 'skill listing'),
  ('team',  1, 2, NULL, 'team listing'),
  ('agent', 1, 77, NULL, 'a listing whose source is gone');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES
  (1, 1, 'v1', decode(repeat('01', 32), 'hex'), '{}'),
  (2, 1, 'v1', decode(repeat('02', 32), 'hex'), '{}'),
  (3, 1, 'team v1', decode(repeat('03', 32), 'hex'), '{}'),
  (3, 2, 'team v2', decode(repeat('04', 32), 'hex'), '{}'),
  (4, 9, 'orphan', decode(repeat('05', 32), 'hex'), '{}');
INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by) VALUES
  (1, 'agent', 2, 1, 1, decode(repeat('01', 32), 'hex'), 'install', 1),
  (1, 'skill', 1, 2, 1, decode(repeat('02', 32), 'hex'), 'install', 1),
  (1, 'team',  3, 3, 2, decode(repeat('04', 32), 'hex'), 'install', 1);
INSERT INTO elitea_marketplace.listing_feedback (listing_id, version_id, kind, rating, author_kind, author_user_id, project_id) VALUES
  (1, 1, 'review', 5, 'person', 1, 1), (2, 1, 'review', 4, 'person', 1, 1), (3, 2, 'review', 3, 'person', 1, 1);
-- Version 0 is the whole listing, and the column is in the primary key.
INSERT INTO elitea_marketplace.listing_signals_daily (listing_id, version_id, day, active_hires, hires_total, dismissed, cohort_30d, retained_30d) VALUES
  (3, 0, '2026-12-01', 1, 1, 0, 0, 0), (3, 2, '2026-12-01', 1, 1, 0, 0, 0);
INSERT INTO p_1.conversation_skills (conversation_id, listing_id, listing_version_id, pinned_by) VALUES (1, 2, 1, 1);
UPDATE p_1.application_versions SET meta = '{"origin_listing_id": 1, "origin_version_id": 1}' WHERE id = 2;
-- A narrowing detaches toolkits (one of them is gone), and a hire names the listing version in its evidence.
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposed_by_user_id, rationale, narrowing, evidence, evidence_digest, applied)
  VALUES (1, 2, 'demote', 'demote', 'person', 1, 'r', '{"remove_toolkit_ids": [1, 99]}', '{}', repeat('a', 64), '{"narrowing": {"remove_toolkit_ids": [1]}}');
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, kind, source, proposer_application_id, execution_id, rationale, evidence, evidence_digest, listing_id, listing_version_id, payload)
  VALUES (1, 'hire_listing', 'workforce_manager', 2, 'exec-1', 'r', '{"listing_id": 1, "version_id": 1}', repeat('b', 64), 1, 1, '{}');

-- A decision of moderation names a key of the catalogue, and a mention an agent.
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at) VALUES
  (gen_random_uuid(), false, 1, 1, '{"entity_id": "github", "issue_type": "x", "project_id": 1}', 'moderation_approved', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"application_id": 2, "project_id": 1, "sender_user_id": 1, "sender": {"id": 1, "name": "A"}}', 'chat_mention', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"project_id": 1, "sender_user_id": 990001, "sender": {"id": 990001, "name": "Gone"}}', 'chat_mention_gone', now(), now());

-- The keys of a credential that names a toolkit.
INSERT INTO elitea_runtime.external_condition_targets (provider, host, repository, sha, credential_key, project_id, toolkit_id, next_poll_at) VALUES
  ('github', 'github.com', 'a/b', repeat('a', 40), 'toolkit:1:1', 1, 1, now()),
  ('github', 'github.com', 'a/b', repeat('b', 40), 'app:github.com:7:8:a/b', 1, 1, now());
INSERT INTO elitea_runtime.external_condition_rate_budgets (credential_key, window_started_at, window_reset_at) VALUES
  ('toolkit:1:1', now(), now()), ('toolkit:1:99', now(), now()), ('app:github.com:7', now(), now());

-- A run whose scope names a project that is gone.
INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key)
  VALUES ('exec-2', 1, 'cmd-2', '1', 2, 1, '1', 'p', 'agent.execute.application.v1', '1', 'bundle', decode(repeat('00', 32), 'hex'), '9/9/1', 'k2');
INSERT INTO p_1.chat_message_group (conversation_id) VALUES (1);

-- The ids that a chat keeps in its metadata: the participant it was started for, the editor test, the
-- heartbeat, the fork source. And the project in the context of a message.
UPDATE p_1.chat_conversations SET meta = '{"is_hidden": true, "heartbeat_application_id": 2,
  "single_participant": {"entity_name": "application", "entity_meta": {"id": 2, "project_id": 1},
                         "entity_settings": {"version_id": 2, "llm_settings": {"model_project_id": 1}}},
  "editor_test": {"project_id": 1, "application_id": 1, "application_version_id": 2, "actor_id": "1"},
  "forked_from": {"conversation_id": 1, "message_id": 3}}' WHERE id = 1;
INSERT INTO p_1.chat_conversations (name, author_id, meta) VALUES
  ('toolkit chat', 1, '{"single_participant": {"entity_name": "toolkit", "entity_meta": {"id": 1, "project_id": 1}}}');
INSERT INTO p_1.chat_message_items (item_type, order_index) VALUES ('context', 0);
INSERT INTO p_1.chat_messages_context (id, context_data, context_type) SELECT id, '{"user_id": 1, "project_id": 1}', 'x' FROM p_1.chat_message_items;

-- The rows above wrote tombstones of their own; the test wants only the two below.
DELETE FROM p_1.chat_sync_tombstones;
-- Tombstones of the chat sync: a chat that is gone keeps its uuid, and a group has a number.
INSERT INTO p_1.chat_sync_tombstones (kind, entity_id, entity_uuid) VALUES
  ('conversation', 55, '11111111-1111-4111-8111-111111111111'), ('message_group', 3, '22222222-2222-4222-8222-222222222222');
`

// childRow is seeded on its own: its parents are not worth a chain of rows.
const childRow = `
INSERT INTO elitea_runtime.code_platform_toolkit_children (effect_id, child_execution_id, child_generation, toolkit_id, toolkit_revision, arguments_sha256)
VALUES (repeat('a', 64), 'exec-1', 1, 1, repeat('c', 64), decode(repeat('00', 32), 'hex'))`

func seedChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, childRow)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `RESET session_replication_role`)
	require.NoError(t, err)
}

// runCore converts the database with the steps of the other stories claimed, as
// the command does in a rehearsal, and returns the options of the run.
func runCore(t *testing.T, pool *pgxpool.Pool, public int64) guidswitch.Options {
	t.Helper()
	ctx := context.Background()
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		PublicProject: public, MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), After: []guidswitch.Step{claimStep{keys: keys}}}
	summary, err := guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, options)
	require.NoError(t, err)
	require.True(t, summary.Finished)
	return options
}

func TestSwitchOfTheMarketplaceAndTheRestOfTheCore(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, marketplaceRows)
	seedChild(t, pool)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	project1 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`)
	user1 := guid(`SELECT uuid::text FROM public.auth_core__user WHERE id = 1`)
	app1p1, app2p1 := guid(`SELECT uuid::text FROM p_1.applications WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.applications WHERE id = 2`)
	twinApp, twinAppVersion := guid(`SELECT uuid::text FROM p_2.applications WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.application_versions WHERE id = 1`)
	twinSkill, twinSkillVersion := guid(`SELECT uuid::text FROM p_2.skills WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.skill_versions WHERE id = 1`)
	skill1p1, team1, team2 := guid(`SELECT uuid::text FROM p_1.skills WHERE id = 1`), guid(`SELECT uuid::text FROM elitea_chat.agent_teams WHERE id = 2`), guid(`SELECT uuid::text FROM elitea_chat.agent_teams WHERE id = 3`)
	tool1p1, tool1p2 := guid(`SELECT uuid::text FROM p_1.elitea_tools WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.elitea_tools WHERE id = 1`)
	chat1 := guid(`SELECT uuid::text FROM p_1.chat_conversations WHERE id = 1`)
	hiredVersion := guid(`SELECT uuid::text FROM p_1.application_versions WHERE id = 2`)
	group1 := guid(`SELECT uuid::text FROM p_1.chat_message_group WHERE conversation_id = 1`)

	listings := column(t, pool, `SELECT uuid::text FROM elitea_marketplace.listings ORDER BY id`)

	// The public project is not named: it is the one that holds the twins.
	options := runCore(t, pool, 0)

	// The entity of a listing is read by the kind of the row, in the project that
	// has it: the twin in the public project, the source in the source project, a
	// team in the shared schema.
	require.Equal(t, []string{twinApp, twinSkill}, column(t, pool, `SELECT entity_id::text FROM elitea_marketplace.listings WHERE entity_id IS NOT NULL ORDER BY seq`))
	require.Equal(t, []string{app1p1, skill1p1, team1}, column(t, pool, `SELECT source_entity_id::text FROM elitea_marketplace.listings WHERE seq <= 3 ORDER BY seq`))
	// The listing of a source that is gone stays, and so does its install: the
	// source has a GUID that no object has.
	gone := guid(`SELECT source_entity_id::text FROM elitea_marketplace.listings WHERE seq = 4`)
	require.NotContains(t, []string{app1p1, app2p1, twinApp}, gone)
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.listing_versions WHERE listing_id = $1::uuid`, listings[3]))

	// A version of an agent or skill keeps the GUID it had. A version of a team
	// has a GUID of its own, one for each counter, and the counter is kept.
	versions := column(t, pool, `SELECT v.version_id::text FROM elitea_marketplace.listing_versions v JOIN elitea_marketplace.listings l ON l.id = v.listing_id ORDER BY l.seq, COALESCE(v.version_number, 0)`)
	require.Len(t, versions, 5)
	require.Equal(t, twinAppVersion, versions[0], "the number 1 is also an agent version of project 1; the public project decides")
	require.Equal(t, twinSkillVersion, versions[1])
	require.NotEqual(t, versions[2], versions[3], "each counter of a team has its own GUID")
	require.NotContains(t, []string{twinAppVersion, twinSkillVersion}, versions[2])
	require.Equal(t, []string{"1", "2"}, column(t, pool, `SELECT version_number::text FROM elitea_marketplace.listing_versions WHERE listing_id = $1::uuid ORDER BY version_number`, listings[2]))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.listing_versions WHERE listing_id <> $1::uuid AND version_number IS NOT NULL`, listings[2]))

	p1 := schemaOf(t, project1)
	// The metadata of a chat names its objects by GUID, and the kind of the participant decides what an id is.
	require.JSONEq(t, fmt.Sprintf(`{"is_hidden": true, "heartbeat_application_id": %q,
	  "single_participant": {"entity_name": "application", "entity_meta": {"id": %[1]q, "project_id": %[2]q},
	                         "entity_settings": {"version_id": %[3]q, "llm_settings": {"model_project_id": %[2]q}}},
	  "editor_test": {"project_id": %[2]q, "application_id": %[4]q, "application_version_id": %[3]q, "actor_id": %[6]q},
	  "forked_from": {"conversation_id": %[5]q, "message_id": 3}}`, app2p1, project1, hiredVersion, app1p1, chat1, user1),
		guid(`SELECT meta::text FROM `+p1+`.chat_conversations WHERE name <> 'toolkit chat'`))
	require.JSONEq(t, fmt.Sprintf(`{"single_participant": {"entity_name": "toolkit", "entity_meta": {"id": %q, "project_id": %q}}}`, tool1p1, project1),
		guid(`SELECT meta::text FROM `+p1+`.chat_conversations WHERE name = 'toolkit chat'`))
	require.JSONEq(t, fmt.Sprintf(`{"user_id": %q, "project_id": %q}`, user1, project1), guid(`SELECT context_data::text FROM `+p1+`.chat_messages_context`))

	// The toolkits of a narrowing, and the listing version of a hire in its evidence.
	require.JSONEq(t, fmt.Sprintf(`{"remove_toolkit_ids": [%q]}`, tool1p1), guid(`SELECT narrowing::text FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'demote'`), "toolkit 99 does not exist")
	require.JSONEq(t, fmt.Sprintf(`{"narrowing": {"remove_toolkit_ids": [%q]}}`, tool1p1), guid(`SELECT applied::text FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'demote'`))
	require.JSONEq(t, fmt.Sprintf(`{"listing_id": %q, "version_id": %q}`, listings[0], twinAppVersion), guid(`SELECT evidence::text FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'hire_listing'`), "the listing version keeps the GUID of its twin, and the listing has the GUID of its row")

	// Installs, reviews and signals follow the version. An installed team finds its
	// listing version, and the version number is the one people saw.
	require.Equal(t, []string{app2p1, skill1p1, team2}, column(t, pool, `SELECT entity_id::text FROM elitea_marketplace.installs ORDER BY entity_kind`))
	require.Equal(t, []string{listings[0], listings[1], listings[2]}, column(t, pool, `SELECT listing_id::text FROM elitea_marketplace.installs ORDER BY entity_kind`))
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.installs i JOIN elitea_marketplace.listing_versions v USING (listing_id, version_id)`))
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.listing_feedback f JOIN elitea_marketplace.listing_versions v USING (listing_id, version_id)`))
	require.Equal(t, 2, scalar[int](t, pool, `SELECT v.version_number FROM elitea_marketplace.installs i JOIN elitea_marketplace.listing_versions v USING (listing_id, version_id) WHERE i.entity_kind = 'team'`))
	require.Equal(t, "00000000-0000-0000-0000-000000000000", guid(`SELECT version_id::text FROM elitea_marketplace.listing_signals_daily WHERE version_id = '00000000-0000-0000-0000-000000000000'`), "0 is all versions, and it is in the key")
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.listing_signals_daily s JOIN elitea_marketplace.listing_versions v USING (listing_id, version_id)`))
	// The version that a conversation pinned, and the origin of a hired agent.
	require.Equal(t, twinSkillVersion, guid(`SELECT listing_version_id::text FROM `+schemaOf(t, project1)+`.conversation_skills`))
	require.Equal(t, listings[1], guid(`SELECT listing_id::text FROM `+schemaOf(t, project1)+`.conversation_skills`))
	require.Equal(t, listings[0], guid(`SELECT meta ->> 'origin_listing_id' FROM `+schemaOf(t, project1)+`.application_versions WHERE id = $1`, hiredVersion))
	require.Equal(t, twinAppVersion, guid(`SELECT meta ->> 'origin_version_id' FROM `+schemaOf(t, project1)+`.application_versions WHERE id = $1`, hiredVersion))

	// The key of a catalogue is not an id. A mention names an agent.
	require.Equal(t, "github", guid(`SELECT meta ->> 'entity_id' FROM centry.notifications WHERE event_type = 'moderation_approved'`))
	require.Equal(t, project1, guid(`SELECT meta ->> 'project_id' FROM centry.notifications WHERE event_type = 'moderation_approved'`))
	require.Equal(t, app2p1, guid(`SELECT meta ->> 'application_id' FROM centry.notifications WHERE event_type = 'chat_mention'`))
	// The sender of a mention is the GUID of the account; a sender whose account
	// is gone, whom only a legal hold still names, keeps the number.
	require.Equal(t, user1+" "+user1, guid(`SELECT (meta ->> 'sender_user_id') || ' ' || (meta #>> '{sender,id}') FROM centry.notifications WHERE event_type = 'chat_mention'`))
	require.Equal(t, "990001 990001", guid(`SELECT (meta ->> 'sender_user_id') || ' ' || (meta #>> '{sender,id}') FROM centry.notifications WHERE event_type = 'chat_mention_gone'`))
	// The rows of the real catalogue hold a suspended webhook's note as well as the three of this test.
	require.Equal(t, 4, scalar[int](t, pool, `SELECT count(*) FROM centry.notifications WHERE project_id = $1::uuid`, project1),
		"the notifications of the project (project, event, meta): %v",
		column(t, pool, `SELECT project_id::text || ' ' || event_type || ' ' || meta::text FROM centry.notifications ORDER BY event_type, seq`))

	// A key of a toolkit, a run of a project that is gone, a child of the code platform.
	key := "toolkit:" + project1 + ":" + tool1p1
	require.ElementsMatch(t, []string{key, "app:github.com:7:8:a/b"}, column(t, pool, `SELECT credential_key FROM elitea_runtime.external_condition_targets`))
	require.ElementsMatch(t, []string{key, "app:github.com:7"}, column(t, pool, `SELECT credential_key FROM elitea_runtime.external_condition_rate_budgets`), "the key of a toolkit that is gone is removed")
	require.Equal(t, []string{"exec-1"}, column(t, pool, `SELECT execution_id FROM elitea_runtime.execution_jobs ORDER BY 1`), "the run of a project that is gone is removed")
	require.Equal(t, tool1p2, guid(`SELECT toolkit_id::text FROM elitea_runtime.code_platform_toolkit_children`))

	// A chat that was deleted before the switch keeps its uuid in its tombstone.
	// The tombstone of a message group held a number and is removed.
	require.Equal(t, []string{"11111111-1111-4111-8111-111111111111"}, column(t, pool, `SELECT entity_id::text FROM `+schemaOf(t, project1)+`.chat_sync_tombstones WHERE kind = 'conversation'`))
	// The sync triggers are off while a chat table converts (convertTable): the rewrite of a
	// participant writes no access_filter tombstone, and the one of a chat that is a uuid by
	// then would fail. The clients read all chats again after the switch.
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM `+schemaOf(t, project1)+`.chat_sync_tombstones WHERE kind = 'access_filter'`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM `+schemaOf(t, project1)+`.chat_sync_tombstones WHERE kind = 'message_group'`))

	// The file of old numbers has the versions of the listings, with the listing in
	// the place of the project.
	raw, err := os.ReadFile(options.MappingFile)
	require.NoError(t, err)
	lines := strings.Split(string(raw), "\n")
	require.Contains(t, lines, "listing_version,1,1,"+twinAppVersion+",,")
	require.Contains(t, lines, "listing_version,3,2,"+versions[3]+",,")

	// The functions that expected digits work with the new names.
	schema := schemaOf(t, project1)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1 AND p.proname = 'chat_sync_bump_conversation' AND pg_get_function_identity_arguments(p.oid) = 'target integer'`, strings.Trim(schema, `"`)))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1 AND p.proname = 'chat_sync_bump_conversation' AND pg_get_function_identity_arguments(p.oid) = 'target uuid'`, strings.Trim(schema, `"`)))
	require.Contains(t, guid(`SELECT prosrc FROM pg_proc WHERE proname = 'grant_gateway_tenant'`), `^p_[0-9a-f]{32}$`)
	require.NotContains(t, guid(`SELECT prosrc FROM pg_proc WHERE proname = 'grant_gateway_role'`), `^p_[0-9]+$`)
	// A memory entry writes its journal with the project that the schema names.
	exec(t, pool, `INSERT INTO `+schema+`.agent_memory_entries (application_id, kind, content, written_by_kind) VALUES ('`+app2p1+`', 'fact', 'x', 'agent')`)
	require.Equal(t, project1, guid(`SELECT project_id::text FROM centry.agent_memory_vector_journal WHERE application_id = $1::uuid`, app2p1))
	// A dead letter takes the project of its envelope.
	exec(t, pool, `INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
 VALUES ('admin_audit:1', 'e', 's', 'r', 1, jsonb_build_object('tenant', jsonb_build_object('project_id', '`+project1+`')))`)
	require.Equal(t, project1, guid(`SELECT project_id::text FROM elitea_runtime.audit_export_dead_letters WHERE source_ref = 'admin_audit:1'`))
	// The deletion of a message group and of a chat writes a tombstone, with ids that are GUIDs.
	exec(t, pool, `DELETE FROM `+schema+`.chat_message_group WHERE conversation_id = '`+chat1+`'`)
	require.Equal(t, group1, guid(`SELECT entity_id::text FROM `+schema+`.chat_sync_tombstones WHERE kind = 'message_group'`))
	require.Equal(t, group1, guid(`SELECT group_id::text FROM `+schema+`.chat_sync_tombstones WHERE kind = 'message_group'`))
	exec(t, pool, `DELETE FROM `+schema+`.chat_conversations WHERE id = '`+chat1+`'`)
	require.Equal(t, chat1, guid(`SELECT entity_uuid::text FROM `+schema+`.chat_sync_tombstones WHERE kind = 'conversation' AND entity_id = '`+chat1+`'`))

	// The comparison with a fresh install knows the column and the function.
	fresh := realDatabase(t)
	have, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	want, err := guidswitch.ReadSignature(ctx, fresh)
	require.NoError(t, err)
	differences, err := guidswitch.Compare(have, want, platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, d := range differences {
		require.NotContains(t, d, "version_number", "the column that the switch adds is an allowed difference")
		require.NotContains(t, d, "chat_sync_bump_conversation", "the function with a new parameter type is an allowed difference")
		require.NotContains(t, d, "elitea_marketplace", "the Marketplace is the same as a fresh install, apart from the allowed ones: %s", d)
		require.NotContains(t, d, "audit_export_dead_letter_project")
		require.NotContains(t, d, "function ", "no function differs in name or parameters: %s", d)
	}
}

// schemaOf is the name of the schema of a project, from the GUID.
func schemaOf(t *testing.T, guid string) string {
	t.Helper()
	name, err := tenantschema.GUIDName(guid)
	require.NoError(t, err)
	return pgx.Identifier{name}.Sanitize()
}

// Two projects fit the twins equally well: no one is asked. The lowest project
// number is the public project, the run says so, and a given project that holds
// fewer twins than another is still refused.
func TestTheSwitchTakesTheLowestProjectWhenTwoFitTheTwinsEqually(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id, shared_owner_id, shared_id) VALUES ('a1', 1, 1, 1);
INSERT INTO p_2.applications (name, owner_id, shared_owner_id, shared_id) VALUES ('b1', 1, 1, 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 1, 1, 1, 'l');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES (1, 1, 'v1', decode(repeat('01', 32), 'hex'), '{}');`)

	fit, err := guidswitch.CheckPublicProject(ctx, pool, 0)
	require.NoError(t, err, "a tie is not a refusal")
	require.EqualValues(t, 1, fit.Project, "the lowest project number")
	require.True(t, fit.Tie)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		NoMappingFile: true, After: []guidswitch.Step{claimStep{keys: keys}}}
	summary, err := guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, options)
	require.NoError(t, err)
	require.EqualValues(t, 1, scalar[int](t, pool, `SELECT (detail ->> 'public project')::int FROM elitea_switch.progress WHERE step = 'map' AND unit = 'marketplace'`))
	require.True(t, scalar[bool](t, pool, `SELECT (detail ->> 'public project tie')::boolean FROM elitea_switch.progress WHERE step = 'map' AND unit = 'marketplace'`),
		"the record of the run names the tie")
	require.Contains(t, strings.Join(summary.Notes, " "), "lowest project number")
}

// A project that is given and holds fewer twins than another is a refusal: the
// setting is stale, and a silent change would unlink the listings.
func TestAGivenPublicProjectThatHoldsFewerTwinsIsStillRefused(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id, shared_owner_id, shared_id) VALUES ('a1', 1, 1, 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 1, 1, 1, 'l');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES (1, 1, 'v1', decode(repeat('01', 32), 'hex'), '{}');`)
	_, err := guidswitch.CheckPublicProject(ctx, pool, 2)
	require.ErrorIs(t, err, guidswitch.ErrBlocked)
	fit, err := guidswitch.CheckPublicProject(ctx, pool, 1)
	require.NoError(t, err)
	require.False(t, fit.Tie)
}

// The check of a finished database reads the catalog and the data, and finds
// what a switch that went wrong would have left.
func TestTheCheckOfAFinishedDatabaseFindsWhatIsLeft(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	rules := guidswitch.DefaultRules()
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, rules)
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Empty(t, report.Problems, "a finished switch has nothing left")

	// A schema named by a number, a function that tests for one, a column that is a
	// number again, and a number in a JSON path.
	exec(t, pool, `CREATE SCHEMA p_77`)
	exec(t, pool, `CREATE FUNCTION public.zz_digits() RETURNS boolean LANGUAGE sql AS $$ SELECT current_schema() ~ '^p_[0-9]+$' $$`)
	exec(t, pool, `UPDATE centry.platform_config SET value = '[1]' WHERE key = 'scope_project_ids'`)
	exec(t, pool, `ALTER TABLE centry.notifications ALTER COLUMN project_id TYPE bigint USING NULL`)
	report, err = guidswitch.Check(ctx, pool, platformmigrations.IDColumns, rules)
	require.NoError(t, err)
	require.True(t, report.Finished)
	problems := map[string]string{}
	for _, p := range report.Problems {
		problems[p.Column] = p.Problem
	}
	require.Contains(t, problems, "schema p_77")
	require.Contains(t, problems, "function public.zz_digits()")
	require.Contains(t, problems, "shared centry.notifications.project_id")
	numberLeft := false
	for _, p := range report.Problems {
		numberLeft = numberLeft || (p.Column == "data" && strings.Contains(p.Problem, "a number is left"))
	}
	require.True(t, numberLeft, "a number in a listed JSON path is found: %v", report.Problems)
}
