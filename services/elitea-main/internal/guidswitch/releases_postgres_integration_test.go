package guidswitch_test

// The releases, the governance objects and the Marketplace objects after the
// switch (story #4682): each object has the GUID its row had in uuid, every
// column and document that names it names that GUID, and the lists keep the order
// they had before it.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
)

const governanceRows = `
INSERT INTO elitea_lifecycle.application_releases (tenant_project_id, application_id, application_version_id, name, definition_digest, definition)
SELECT 1, 1, 1, 'r' || n, decode(repeat(lpad(to_hex(n), 2, '0'), 32), 'hex'), '{}' FROM generate_series(1, 12) AS n;
INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) VALUES (1, 'team-p1', 1);
INSERT INTO elitea_lifecycle.application_release_heads (tenant_project_id, application_id, release_id, cause) VALUES (1, 1, 12, 'publish');
INSERT INTO elitea_lifecycle.release_gates (tenant_project_id, application_id, kind, candidate_version_id, current_release_id) VALUES (1, 1, 'change', 1, 11);
INSERT INTO elitea_lifecycle.change_requests (tenant_project_id, application_id, kind, risk_tier, proposed_by, summary, candidate_version_id, version_name, release_id, gate_id, current_release_id)
  VALUES (1, 1, 'release', 'low', 1, 'publish it', 1, 'v1', 12, 2, 11);
INSERT INTO elitea_lifecycle.change_request_approvals (change_request_id, proposed_by, approver_id) VALUES (1, 1, 2);
INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES (1, 'granted', 1);
-- The consent of an old row whose seq is not its number: the table refuses an update.
ALTER TABLE elitea_lifecycle.monitoring_consents DISABLE TRIGGER USER;
UPDATE elitea_lifecycle.monitoring_consents SET seq = 500;
ALTER TABLE elitea_lifecycle.monitoring_consents ENABLE TRIGGER USER;
INSERT INTO elitea_runtime.agent_heartbeats (wake_id, project_id, application_id, release_id, version_id, owner_user_id, outcome)
  VALUES (gen_random_uuid(), 1, 1, 12, 1, 1, 'no_op');
INSERT INTO p_1.delegation_grants (project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id, requested_set, requested_digest, grant_set, digest, state) VALUES
  (1, 1, 2, 'sub_agent', 1, '[]', repeat('a', 64), '[]', repeat('a', 64), 'pending'),
  (1, 1, 3, 'sub_agent', 2, '[]', repeat('b', 64), '[]', repeat('b', 64), 'pending');
UPDATE p_1.delegation_grants SET state = 'superseded', superseded_by = 2 WHERE id = 1;
UPDATE p_1.delegation_grants SET callee_entity_id = 2 WHERE id = 2;
INSERT INTO elitea_lifecycle.agent_proposals (project_id, proposer_application_id, proposed_for_user_id, execution_id, ephemeral_agent_id, spec_digest, rationale, draft)
  VALUES (1, 2, 1, 'exec-p', 'a_00000001', repeat('a', 64), 'r', '{}');
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposed_by_user_id, rationale, evidence_digest, applied)
  VALUES (1, 1, 'demote', 'demote', 'person', 1, 'r', repeat('b', 64),
  '{"release_id": 12, "published_version_id": 1, "draft_version_id": 1, "detached_toolkit_ids": [1, 99],
    "published_versions": [{"version_id": 1, "narrowed": true, "release_id": 11, "detached_toolkit_ids": [2]}]}');
INSERT INTO elitea_lifecycle.agent_automatic_actions (project_id, application_id, kind, rule, stage, proposal_id, status, evidence, evidence_digest) VALUES
  (1, 1, 'auto_hire', 'r_hire', NULL, 1, 'applied', '{"proposal_id": 1, "proposer_application_id": 2, "owner_id": 1}', repeat('c', 64)),
  (1, 2, 'auto_hire', 'r_hire', NULL, NULL, 'applied', '{"source": "marketplace_listing", "workforce_proposal_id": 1}', repeat('d', 64)),
  (1, 1, 'auto_dismiss', 'r_demote', 'watch', 1, 'applied', '{}', repeat('e', 64));
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, auto_hire_proposal_id, certified_release_id, retire_snapshot) VALUES
  (1, 1, 1, 12, '{"published_versions": [{"id": 1, "status": "published"}], "withdrawn_releases": [11, 12, 77], "head_release_id": 12,
                  "rosters": [{"conversation_id": 1, "participant_id": 1, "entity_settings": {"version_id": 1, "llm_settings": {"model_project_id": 2}}}, {"conversation_id": 1, "participant_id": 77, "entity_settings": {"version_id": "1"}}],
                  "leads": [{"conversation_id": 1, "floor": {"policy": "lead", "lead_participant_id": 1}}], "teams": [{"team_id": 2, "version_id": 1}],
                  "public_twins": {"applications": [{"id": 1, "owner_id": 2, "shared_owner_id": 1, "shared_id": 1, "meta": {"default_version_id": 1, "parent_entity_id": 1, "parent_project_id": 2}}],
                                   "versions": [{"id": 1, "application_id": 1, "author_id": 1, "shared_owner_id": 1, "shared_id": 1, "llm_settings": {"model_project_id": 2},
                                                 "meta": {"source_application_id": "2", "source_project_id": "1", "source_version_id": "2", "published_by": 1}}]}}'),
  (1, 2, 1, NULL, NULL)
ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET auto_hire_proposal_id = EXCLUDED.auto_hire_proposal_id,
  certified_release_id = EXCLUDED.certified_release_id, retire_snapshot = EXCLUDED.retire_snapshot;
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at) VALUES
  (gen_random_uuid(), false, 1, 1, '{"grant_id": 2, "caller_application_id": 1, "callee_application_id": 2}', 'grant_test', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"proposal_id": 1, "application_id": 1}', 'proposal_test', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"automatic_action_id": 3}', 'action_test', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"listing_id": 1, "version_id": 1, "application_id": 2}', 'yank_test', now(), now()),
  (gen_random_uuid(), false, 1, 1, '{"application_id": 2, "version_id": 2}', 'own_version_test', now(), now());
`

func TestSwitchOfReleasesAndGovernanceObjects(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, marketplaceRows)
	exec(t, pool, governanceRows)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	of := func(table string) []string { return column(t, pool, `SELECT uuid::text FROM `+table+` ORDER BY id`) }
	releases, listings := of("elitea_lifecycle.application_releases"), of("elitea_marketplace.listings")
	// The rows of realRows hold a gate of project 2, without a release.
	gate, change := of("elitea_lifecycle.release_gates")[1], of("elitea_lifecycle.change_requests")[0]
	approval, consent := of("elitea_lifecycle.change_request_approvals")[0], of("elitea_lifecycle.monitoring_consents")[0]
	proposal, heartbeat := of("elitea_lifecycle.agent_proposals")[0], of("elitea_runtime.agent_heartbeats")[0]
	workforce, actions := of("elitea_lifecycle.agent_workforce_proposals"), of("elitea_lifecycle.agent_automatic_actions")
	grants := of("p_1.delegation_grants")
	demotion := guid(`SELECT uuid::text FROM elitea_lifecycle.agent_workforce_proposals WHERE applied ? 'published_versions'`)
	project1, user1 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM public.auth_core__user WHERE id = 1`)
	project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	apps, versions := of("p_1.applications"), of("p_1.application_versions")
	tools := of("p_1.elitea_tools")
	twinApp, twinVersion := guid(`SELECT uuid::text FROM p_2.applications WHERE id = 1`), guid(`SELECT uuid::text FROM p_2.application_versions WHERE id = 1`)
	chat, team := guid(`SELECT uuid::text FROM p_1.chat_conversations WHERE id = 1`), guid(`SELECT uuid::text FROM elitea_chat.agent_teams WHERE id = 2`)
	participant := guid(`SELECT uuid::text FROM p_1.chat_participants WHERE id = 1`)
	require.NotEqual(t, proposal, workforce[0])

	runCore(t, pool, 2)

	// Every object has the GUID of its row, and the old number is its place in the order.
	require.Equal(t, releases, column(t, pool, `SELECT id::text FROM elitea_lifecycle.application_releases ORDER BY seq`))
	require.Equal(t, listings, column(t, pool, `SELECT id::text FROM elitea_marketplace.listings ORDER BY seq`))
	require.Equal(t, workforce, column(t, pool, `SELECT id::text FROM elitea_lifecycle.agent_workforce_proposals ORDER BY seq`))
	require.Equal(t, actions, column(t, pool, `SELECT id::text FROM elitea_lifecycle.agent_automatic_actions ORDER BY seq`))
	require.Equal(t, approval, guid(`SELECT id::text FROM elitea_lifecycle.change_request_approvals`))
	require.Equal(t, change, guid(`SELECT change_request_id::text FROM elitea_lifecycle.change_request_approvals`))
	require.Equal(t, consent+" 1", guid(`SELECT id::text || ' ' || seq FROM elitea_lifecycle.monitoring_consents`), "the old number is in seq")
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'elitea_lifecycle.monitoring_consents'::regclass AND NOT tgisinternal AND tgenabled <> 'O'`), "the table is append-only again")

	// The columns that name them.
	require.Equal(t, releases[11], guid(`SELECT release_id::text FROM elitea_lifecycle.application_release_heads`))
	require.Equal(t, gate+" "+releases[10], guid(`SELECT id::text || ' ' || coalesce(current_release_id::text, 'NULL') FROM elitea_lifecycle.release_gates WHERE id = $1::uuid`, gate))
	require.Equal(t, change+" "+releases[11]+" "+gate+" "+releases[10],
		guid(`SELECT id::text || ' ' || coalesce(release_id::text, 'NULL') || ' ' || coalesce(gate_id::text, 'NULL') || ' ' || coalesce(current_release_id::text, 'NULL') FROM elitea_lifecycle.change_requests`))
	require.Equal(t, heartbeat+" "+releases[11], guid(`SELECT id::text || ' ' || release_id::text FROM elitea_runtime.agent_heartbeats`))
	p1 := schemaOf(t, project1)
	require.Equal(t, grants, column(t, pool, `SELECT id::text FROM `+p1+`.delegation_grants ORDER BY seq`))
	require.Equal(t, grants[1], guid(`SELECT superseded_by::text FROM `+p1+`.delegation_grants WHERE superseded_by IS NOT NULL`))

	// A proposal is an agent proposal or a workforce proposal: the kind of the action says which.
	require.Equal(t, proposal, guid(`SELECT proposal_id::text FROM elitea_lifecycle.agent_automatic_actions WHERE seq = 1`))
	require.Equal(t, workforce[0], guid(`SELECT proposal_id::text FROM elitea_lifecycle.agent_automatic_actions WHERE seq = 3`))
	require.JSONEq(t, `{"proposal_id": "`+proposal+`", "proposer_application_id": "`+apps[1]+`", "owner_id": "`+user1+`"}`,
		guid(`SELECT evidence::text FROM elitea_lifecycle.agent_automatic_actions WHERE seq = 1`))
	require.Equal(t, workforce[0], guid(`SELECT evidence ->> 'workforce_proposal_id' FROM elitea_lifecycle.agent_automatic_actions WHERE seq = 2`))
	require.Equal(t, proposal, guid(`SELECT auto_hire_proposal_id::text FROM elitea_lifecycle.agent_registry WHERE application_id = $1::uuid`, apps[0]), "hired from an agent proposal")
	require.Equal(t, workforce[0], guid(`SELECT auto_hire_proposal_id::text FROM elitea_lifecycle.agent_registry WHERE application_id = $1::uuid`, apps[1]), "hired from the Marketplace")

	// The documents.
	require.JSONEq(t, `{"release_id": "`+releases[11]+`", "published_version_id": "`+versions[0]+`", "draft_version_id": "`+versions[0]+`", "detached_toolkit_ids": ["`+tools[0]+`"],
	  "published_versions": [{"version_id": "`+versions[0]+`", "narrowed": true, "release_id": "`+releases[10]+`", "detached_toolkit_ids": ["`+tools[1]+`"]}]}`,
		guid(`SELECT applied::text FROM elitea_lifecycle.agent_workforce_proposals WHERE id = $1::uuid`, demotion))
	// A participant that is gone gets a GUID that names nothing: the reinstatement skips it.
	goneParticipant := guid(`SELECT retire_snapshot #>> '{rosters,1,participant_id}' FROM elitea_lifecycle.agent_registry WHERE retire_snapshot IS NOT NULL`)
	_, isGUID := objectids.Param[objectids.ParticipantID](goneParticipant)
	require.True(t, isGUID, goneParticipant)
	require.JSONEq(t, `{"published_versions": [{"id": "`+versions[0]+`", "status": "published"}], "withdrawn_releases": ["`+releases[10]+`", "`+releases[11]+`"], "head_release_id": "`+releases[11]+`",
	  "rosters": [{"conversation_id": "`+chat+`", "participant_id": "`+participant+`", "entity_settings": {"version_id": "`+versions[0]+`", "llm_settings": {"model_project_id": "`+project2+`"}}},
	              {"conversation_id": "`+chat+`", "participant_id": "`+goneParticipant+`", "entity_settings": {"version_id": "`+versions[0]+`"}}],
	  "leads": [{"conversation_id": "`+chat+`", "floor": {"policy": "lead", "lead_participant_id": "`+participant+`"}}], "teams": [{"team_id": "`+team+`", "version_id": "`+versions[0]+`"}],
	  "public_twins": {"applications": [{"id": "`+twinApp+`", "owner_id": "`+project2+`", "shared_owner_id": "`+project1+`", "shared_id": "`+apps[0]+`",
	                                     "meta": {"default_version_id": "`+twinVersion+`", "parent_entity_id": null, "parent_project_id": "`+project2+`"}}],
	                   "versions": [{"id": "`+twinVersion+`", "application_id": "`+twinApp+`", "author_id": "`+user1+`", "shared_owner_id": "`+project1+`", "shared_id": "`+versions[0]+`", "llm_settings": {"model_project_id": "`+project2+`"},
	                                 "meta": {"source_application_id": "`+apps[1]+`", "source_project_id": "`+project1+`", "source_version_id": "`+versions[1]+`", "published_by": "`+user1+`"}}]}}`,
		guid(`SELECT retire_snapshot::text FROM elitea_lifecycle.agent_registry WHERE retire_snapshot IS NOT NULL`), "the twins are rows of the public project")
	notice := func(event string) string {
		return guid(`SELECT meta::text FROM centry.notifications WHERE event_type = $1`, event)
	}
	require.JSONEq(t, `{"grant_id": "`+grants[1]+`", "caller_application_id": "`+apps[0]+`", "callee_application_id": "`+apps[1]+`"}`, notice("grant_test"))
	require.JSONEq(t, `{"proposal_id": "`+workforce[0]+`", "application_id": "`+apps[0]+`"}`, notice("proposal_test"))
	require.JSONEq(t, `{"automatic_action_id": "`+actions[2]+`"}`, notice("action_test"))
	require.JSONEq(t, `{"listing_id": "`+listings[0]+`", "version_id": "`+twinVersion+`", "application_id": "`+apps[1]+`"}`, notice("yank_test"), "the version of the listing")
	require.JSONEq(t, `{"application_id": "`+apps[1]+`", "version_id": "`+versions[1]+`"}`, notice("own_version_test"), "a version of the project")

	// The newest release is the same as before the switch, and so is the order of
	// the list. A release that is recorded now is the newest one.
	ctx := context.Background()
	store, err := repos.NewAgentReleases(pool)
	require.NoError(t, err)
	projectID, ok := objectids.Param[objectids.ProjectID](project1)
	require.True(t, ok)
	applicationID, ok := objectids.Param[objectids.ApplicationID](apps[0])
	require.True(t, ok)
	names := func() []string {
		list, err := store.ListReleases(ctx, projectID, applicationID)
		require.NoError(t, err)
		var out []string
		for _, release := range list {
			out = append(out, release.Name)
		}
		return out
	}
	require.Equal(t, []string{"r12", "r11", "r10", "r9", "r8", "r7", "r6", "r5", "r4", "r3", "r2", "r1"}, names())
	exec(t, pool, `INSERT INTO elitea_lifecycle.application_releases (tenant_project_id, application_id, application_version_id, name, definition_digest, definition)
VALUES ($1, $2, $3, 'r13', decode(repeat('ab', 32), 'hex'), '{}')`, project1, apps[0], versions[0])
	require.Equal(t, "r13", names()[0])
}

// The rows of a Marketplace list that are equal in everything a person sees keep
// the order of their numbers.
func TestTheMarketplaceListKeepsItsOrder(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, `
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name, created_at)
SELECT 'agent', 1, 100 + n, NULL, 'l' || lpad(n::text, 2, '0'), '2026-11-01' FROM generate_series(1, 15) AS n;
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition)
SELECT n, n, 'v', decode(repeat(lpad(to_hex(n), 2, '0'), 32), 'hex'), '{}' FROM generate_series(1, 15) AS n;`)
	before := column(t, pool, `SELECT name FROM elitea_marketplace.listings ORDER BY created_at DESC, id DESC`)

	runCore(t, pool, 2)

	project2 := scalar[string](t, pool, `SELECT id::text FROM centry.project WHERE name = 'two'`)
	projectID, ok := objectids.Param[objectids.ProjectID](scalar[string](t, pool, `SELECT id::text FROM centry.project WHERE name <> 'two' LIMIT 1`))
	require.True(t, ok)
	var after []string
	for offset := 0; offset < 15; offset += 5 {
		page, err := marketplace.Search(context.Background(), pool, marketplace.SearchParams{ProjectID: projectID, PublicSchema: schemaOf(t, project2), Sort: "newest", Limit: 5, Offset: offset})
		require.NoError(t, err)
		for _, row := range page.Rows {
			after = append(after, row.Name)
		}
	}
	require.Equal(t, before, after)
}

// A team version names its members by listing. The switch changes those ids, so the
// digest of the version and of its installs is computed again.
func TestTheDigestOfATeamVersionFollowsItsMembers(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	definition := `{"kind": "team", "name": "t", "members": [{"position": 1, "listing_id": 1, "version_id": 1, "name": "m", "digest": "aa"}]}`
	digest, err := marketplace.DigestOf(json.RawMessage(definition), marketplace.Requirements{})
	require.NoError(t, err)
	exec(t, pool, `INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 1, 1, 1, 'member'), ('team', 2, 1, NULL, 'team')`)
	exec(t, pool, `INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES (1, 1, 'member v1', decode(repeat('01', 32), 'hex'), '{}'), (2, 1, 'team v1', $1, $2::jsonb)`, digest[:], definition)
	exec(t, pool, `INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by) VALUES (2, 'team', 1, 2, 1, $1, 'install', 1)`, digest[:])
	member := scalar[string](t, pool, `SELECT uuid::text FROM elitea_marketplace.listings WHERE id = 1`)

	runCore(t, pool, 2)

	stored := scalar[string](t, pool, `SELECT definition::text FROM elitea_marketplace.listing_versions WHERE name = 'team v1'`)
	def, err := marketplace.ParseTeamDefinition(json.RawMessage(stored))
	require.NoError(t, err)
	require.Equal(t, member, def.Members[0].ListingID.String())
	require.Equal(t, scalar[string](t, pool, `SELECT version_id::text FROM elitea_marketplace.listing_versions WHERE name = 'member v1'`), def.Members[0].VersionID.String(),
		"the version of the listing of the member")
	want, err := marketplace.DigestOf(json.RawMessage(stored), marketplace.Requirements{})
	require.NoError(t, err)
	require.NotEqual(t, digest, want)
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT digest FROM elitea_marketplace.listing_versions WHERE name = 'team v1'`))
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT digest FROM elitea_marketplace.installs`))
}
