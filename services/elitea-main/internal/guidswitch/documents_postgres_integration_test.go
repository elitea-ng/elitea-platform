package guidswitch_test

// The ids inside stored documents that no column shows (epic #4672): the sets of
// a delegation grant, the skills of an old answer, the copies of a version, the
// payloads of open requests and waiting e-mails, and the open plans of the
// administration tools.

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

const versionMetaCopy = `{"origin_listing_id": 1, "origin_version_id": 1, "parent_entity_id": 1, "parent_project_id": 2, "published_by": 1,
  "source_application_id": "2", "source_project_id": "1", "source_version_id": "2", "workforce": {"proposal_id": 1}, "attachment_storage": {"toolkit_id": 2}}`

const documentRows = `
INSERT INTO elitea_lifecycle.agent_proposals (project_id, proposer_application_id, proposed_for_user_id, execution_id, ephemeral_agent_id, spec_digest, rationale, draft)
  VALUES (1, 2, 1, 'exec-p', 'a_00000001', repeat('a', 64), 'r', '{}');
INSERT INTO p_1.skill_versions (skill_id, name, instructions, author_id) VALUES (1, 'v1', 'i', 1);
INSERT INTO p_1.chat_message_group (conversation_id, meta) VALUES (1, '{"invoked_skills": [
  {"skill_id": 1, "skill_version_id": 1, "name": "s1"}, {"skill_id": 88, "skill_version_id": 89, "name": "deleted"}]}');
UPDATE p_1.chat_conversations SET meta = '{"context_strategy": {"summary_llm_settings": {"model_project_id": 2}}, "attachment_storage": {"toolkit_id": 1}, "project_id": 1}' WHERE id = 1;
INSERT INTO p_1.chat_conversations (name, author_id, meta) VALUES
  ('fork', 1, '{"forked_from": {"conversation_id": 1, "message_id": 3, "message_uuid": "22222222-2222-4222-8222-222222222222"}}'),
  ('old fork', 1, '{"forked_from": {"conversation_id": 1, "message_id": 3}}');
INSERT INTO p_1.pipeline_triggers (application_id, version_id, token_id, token_hash, secret_name, created_by, target_kind, target_conversation_uuid, target_prompt, target_grant)
  VALUES (2, 2, 'tok', decode(repeat('00', 32), 'hex'), 'n', 1, 'workspace_thread', gen_random_uuid(), 'go on', '{"start": {"participant_id": 1}}');
INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin, grant_id, grant_json, max_continuations, deadline, last_execution_id)
  VALUES (repeat('a', 32), 1, 1, gen_random_uuid(), 'cloud', gen_random_uuid(), '{"start": {"participant_id": 1}}', 1, now(), repeat('a', 32));
INSERT INTO elitea_lifecycle.application_releases (tenant_project_id, application_id, application_version_id, name, definition_digest, definition, toolkit_pins)
  VALUES (1, 1, 1, 'r', decode(repeat('01', 32), 'hex'), '{}', '[{"toolkit_id": 1, "configurations": [{"project_id": 2, "title": "a"}, {"title": "b"}]}]');
INSERT INTO elitea_lifecycle.version_revisions (tenant_project_id, application_id, application_version_id, revision, snapshot)
  VALUES (1, 1, 1, 1, '{"meta": ` + versionMetaCopy + `, "pipeline_settings": {"nodes": [{"toolkit_id": 1, "application_id": 2}]}}');
UPDATE p_1.application_versions SET meta = '` + versionMetaCopy + `' WHERE id = 1;
INSERT INTO elitea_runtime.index_registry (project_id, toolkit_id, name, state, history)
  VALUES (1, 1, 'docs', 'completed', '[{"toolkit_id": 1, "index_configuration": {"configuration_project_id": 2, "model_project_id": 1}}]');
INSERT INTO centry.moderation_state (user_id, project_id, issue_type, description, meta) VALUES (1, 1, 'project', 'd', '{"created_project_id": 2}');
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposed_by_user_id, rationale, evidence_digest, payload)
  VALUES (1, 1, 'demote', 'demote', 'person', 1, 'documents', repeat('b', 64), '{"hired_agent_id": 2}');
INSERT INTO elitea_runtime.security_signal_notification_deliveries (route_id, signal_event_id, recipient_user_id, channel, state, payload)
  SELECT min(id), gen_random_uuid(), 1, 'email', 'pending', '{"event_id": "x", "project_id": 1}' FROM elitea_runtime.security_signal_notification_routes;
INSERT INTO elitea_runtime.security_signal_notification_deliveries (route_id, signal_event_id, recipient_user_id, channel, state, payload)
  SELECT min(id), gen_random_uuid(), 2, 'email', 'pending', '{"event_id": "y", "project_id": 0}' FROM elitea_runtime.security_signal_notification_routes;
INSERT INTO elitea_auth.admin_plans (id, person_id, client_id, token_id, credential_kind, tool, fingerprint, state, level, steps, standing_hash, grant_hash, expires_at) VALUES
  ('pl_' || repeat('1', 32), 1, 'c', '1', 'mcp', 't', repeat('1', 64), 'ready', 'none', '[{"id": "x"}]', repeat('a', 64), repeat('a', 64), now() + interval '30 minutes');
INSERT INTO elitea_auth.admin_plan_payloads (plan_id, steps) VALUES ('pl_' || repeat('1', 32), '[{"index": 0, "params": {"project_id": 1}}]');
`

// seedGrants makes the grant 2 -> 3, and the grant 1 -> 2 whose closure pins it.
func seedGrants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	set := func(keys ...string) delegationgrant.GrantSet {
		var s delegationgrant.GrantSet
		for _, key := range keys {
			s.Toolkits = append(s.Toolkits, delegationgrant.ToolkitGrant{Key: key, Tools: delegationgrant.Tools{Mode: delegationgrant.ToolsAllExcept}})
		}
		return s
	}
	lower, upper := set("toolkit:2", "builtin:memory"), set("toolkit:1", "toolkit:99")
	insert := `INSERT INTO p_1.delegation_grants (project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id, requested_set, requested_digest, grant_set, digest, omitted, drift, closure)
VALUES (1, $1, $2, 'sub_agent', 2, $3::jsonb, $4, $3::jsonb, $5, $6::jsonb, $7::jsonb, $8::jsonb)`
	// The digest of the lower grant was valid, but the digest of its request was not.
	exec(t, pool, insert, 2, 1, string(lower.Canonical()), stale, lower.Digest(), `[]`, nil, nil)
	exec(t, pool, insert, 1, 2, string(upper.Canonical()), upper.Digest(), upper.Digest(),
		`[{"kind": "toolkit", "name": "toolkit:2"}, {"kind": "tool", "name": "7", "toolkit": "toolkit:2"}, {"kind": "toolkit", "name": "toolkit:99"}]`,
		`{"callee_version_id": 2, "digest": "x", "added": [{"kind": "toolkit", "name": "toolkit:1"}]}`,
		fmt.Sprintf(`{"1": %q, "7700": %q}`, lower.Digest(), lower.Digest()))
}

const stale = "00000000000000000000000000000000000000000000000000000000000000aa"

func TestSwitchOfTheIdsInsideDocuments(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, marketplaceRows)
	exec(t, pool, documentRows)
	seedGrants(t, pool)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	of := func(table string) []string { return column(t, pool, `SELECT uuid::text FROM `+table+` ORDER BY id`) }
	projects, users := of("centry.project"), of("public.auth_core__user")
	apps, versions, tools := of("p_1.applications"), of("p_1.application_versions"), of("p_1.elitea_tools")
	skill, skillVersion := of("p_1.skills")[0], of("p_1.skill_versions")[0]
	chat, participant := of("p_1.chat_conversations")[0], of("p_1.chat_participants")[0]
	listing, proposal := of("elitea_marketplace.listings")[0], of("elitea_lifecycle.agent_proposals")[0]
	otherApp := of("p_2.applications")[0]

	// The digest steps lift the guard of the frozen releases, as in the upgrade.
	digestsBefore, digestsAfter := guidswitch.DigestSteps(guidswitch.DigestReaders{Old: guidswitch.LegacyVersionReader(pool)})
	runTheSwitch(t, pool, append(guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{}), digestsBefore), append(guidswitch.RuntimeAfterSteps(), digestsAfter))
	p1 := schemaOf(t, projects[0])

	// The grants. The agent 1 is the callee of the lower grant, 2 of the upper one.
	type grant struct{ RequestedDigest, Digest, Set, Omitted, Drift, Closure string }
	read := func(callee string) (g grant) {
		require.NoError(t, json.Unmarshal([]byte(guid(`SELECT jsonb_build_object('RequestedDigest', requested_digest, 'Digest', digest, 'Set', grant_set::text,
 'Omitted', omitted::text, 'Drift', drift::text, 'Closure', closure::text)::text FROM `+p1+`.delegation_grants WHERE callee_entity_id = $1::uuid`, callee)), &g))
		return g
	}
	lower, upper := read(apps[0]), read(apps[1])
	for _, g := range []grant{lower, upper} {
		set, err := delegationgrant.ParseGrantSet([]byte(g.Set))
		require.NoError(t, err)
		require.Equal(t, set.Digest(), g.Digest, "the digest is of the set as it is now")
	}
	require.Contains(t, lower.Set, `"toolkit:`+tools[1]+`"`)
	require.Contains(t, lower.Set, `"builtin:memory"`)
	require.Equal(t, stale, lower.RequestedDigest, "a digest that did not match stays")
	require.Equal(t, upper.Digest, upper.RequestedDigest)
	require.Contains(t, upper.Set, `"toolkit:`+tools[0]+`"`)
	require.NotContains(t, upper.Set, `"toolkit:99"`, "the toolkit is gone")
	require.JSONEq(t, `[{"kind": "toolkit", "name": "toolkit:`+tools[1]+`"}, {"kind": "tool", "name": "7", "toolkit": "toolkit:`+tools[1]+`"}]`, upper.Omitted)
	require.JSONEq(t, `{"callee_version_id": "`+versions[1]+`", "digest": "x", "added": [{"kind": "toolkit", "name": "toolkit:`+tools[0]+`"}]}`, upper.Drift)
	require.JSONEq(t, `{"`+apps[0]+`": "`+lower.Digest+`"}`, upper.Closure, "the pin follows the digest, and the agent that is gone leaves")

	// A chat and its messages.
	var skills []struct {
		SkillID        objectids.SkillID         `json:"skill_id"`
		SkillVersionID *objectids.SkillVersionID `json:"skill_version_id"`
		Name           string                    `json:"name"`
	}
	require.NoError(t, json.Unmarshal([]byte(guid(`SELECT (meta -> 'invoked_skills')::text FROM `+p1+`.chat_message_group WHERE meta ? 'invoked_skills'`)), &skills))
	require.Len(t, skills, 2)
	require.Equal(t, skill, skills[0].SkillID.String())
	require.Equal(t, skillVersion, skills[0].SkillVersionID.String())
	require.True(t, skills[1].SkillID.Valid(), "a deleted skill keeps its name and gets an id that names nothing")
	require.Equal(t, "deleted", skills[1].Name)
	meta := func(name string) string {
		return guid(`SELECT meta::text FROM `+p1+`.chat_conversations WHERE name = $1`, name)
	}
	require.JSONEq(t, `{"context_strategy": {"summary_llm_settings": {"model_project_id": "`+projects[1]+`"}}, "attachment_storage": {"toolkit_id": "`+tools[0]+`"}, "project_id": "`+projects[0]+`"}`, meta("c1"))
	const message = "22222222-2222-4222-8222-222222222222"
	require.JSONEq(t, `{"forked_from": {"conversation_id": "`+chat+`", "message_id": "`+message+`", "message_uuid": "`+message+`"}}`, meta("fork"))
	require.JSONEq(t, `{"forked_from": {"conversation_id": "`+chat+`"}}`, meta("old fork"))

	// What starts the next run.
	start := `{"start": {"participant_id": "` + participant + `"}}`
	require.JSONEq(t, start, guid(`SELECT target_grant::text FROM `+p1+`.pipeline_triggers WHERE target_grant IS NOT NULL`))
	require.JSONEq(t, start, guid(`SELECT grant_json::text FROM elitea_runtime.run_chains`))

	// The copies of a version say the same as the version.
	copied := guid(`SELECT (snapshot -> 'meta')::text FROM elitea_lifecycle.version_revisions`)
	require.JSONEq(t, `{"origin_listing_id": "`+listing+`", "origin_version_id": `+quotedVersionOf(t, pool, listing)+`, "parent_entity_id": "`+otherApp+`", "parent_project_id": "`+projects[1]+`", "published_by": "`+users[0]+`",
  "source_application_id": "`+apps[1]+`", "source_project_id": "`+projects[0]+`", "source_version_id": "`+versions[1]+`", "workforce": {"proposal_id": "`+proposal+`"}, "attachment_storage": {"toolkit_id": "`+tools[1]+`"}}`, copied)
	require.JSONEq(t, guid(`SELECT meta::text FROM `+p1+`.application_versions WHERE id = $1::uuid`, versions[0]), copied)
	require.JSONEq(t, `{"nodes": [{"toolkit_id": "`+tools[0]+`", "application_id": "`+apps[1]+`"}]}`, guid(`SELECT (snapshot -> 'pipeline_settings')::text FROM elitea_lifecycle.version_revisions`))
	require.JSONEq(t, `[{"toolkit_id": "`+tools[0]+`", "configurations": [{"project_id": "`+projects[1]+`", "title": "a"}, {"title": "b"}]}]`,
		guid(`SELECT toolkit_pins::text FROM elitea_lifecycle.application_releases`))

	// The rest of the platform.
	require.JSONEq(t, `[{"toolkit_id": "`+tools[0]+`", "index_configuration": {"configuration_project_id": "`+projects[1]+`", "model_project_id": "`+projects[0]+`"}}]`,
		guid(`SELECT history::text FROM elitea_runtime.index_registry`))
	require.JSONEq(t, `{"created_project_id": "`+projects[1]+`"}`, guid(`SELECT meta::text FROM centry.moderation_state`))
	require.JSONEq(t, `{"hired_agent_id": "`+apps[1]+`"}`, guid(`SELECT payload::text FROM elitea_lifecycle.agent_workforce_proposals WHERE rationale = 'documents'`))
	mail := func(event string) string {
		return guid(`SELECT payload::text FROM elitea_runtime.security_signal_notification_deliveries WHERE payload ->> 'event_id' = $1`, event)
	}
	require.JSONEq(t, `{"event_id": "x", "project_id": "`+projects[0]+`"}`, mail("x"))
	require.JSONEq(t, `{"event_id": "y", "project_id": null}`, mail("y"), "a signal of the platform has no project")

	// An open plan of the administration tools is closed, and its input is gone.
	require.Equal(t, "expired expired", guid(`SELECT state || ' ' || outcome FROM elitea_auth.admin_plans WHERE closed_at IS NOT NULL`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_auth.admin_plan_payloads`))
}

// quotedVersionOf is the GUID of the only version of a listing, as JSON.
func quotedVersionOf(t *testing.T, pool *pgxpool.Pool, listing string) string {
	t.Helper()
	return `"` + scalar[string](t, pool, `SELECT version_id::text FROM elitea_marketplace.listing_versions WHERE listing_id = $1::uuid`, listing) + `"`
}
