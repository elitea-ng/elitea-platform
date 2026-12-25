package repos

// #1855: the orphan sweep's reference set, against real PostgreSQL because
// it is hand-written SQL over every tenant schema and the lifecycle store.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
)

func TestAgentMediaReferencesReadEveryPlaceAURLIsKept(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	ctx := context.Background()
	file := func(c string) string { return strings.Repeat(c, 64) + ".png" }
	url := func(project uint64, f string) string {
		return "/api/v2/agent_media/" + objectids.ProjectIDFromTestNumber(project).String() + "/" + f
	}

	pack := `{"schema":"elitea.avatar_pack/v1","slots":{"still":{"url":"` + url(1, file("a")) + `","media_type":"image/png"}}}`
	icon := `{"icon_meta":{"url":"` + url(7, file("b")) + `"}}`
	if _, err := pool.Exec(ctx, tq(`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES ($1, 'Avatar Agent', 'fixture', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`), na(61)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, tq(`
INSERT INTO p_00000000000000000000000000000001.application_versions (
    id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, avatar_pack, created_at
) VALUES (
    $3, $4, 'base', 'draft', '00000000-0000-0000-0000-000000000011',
    '{}'::jsonb, '', '[]'::json, '', 'agent', $1::jsonb, '{}'::jsonb, $2::jsonb, now() AT TIME ZONE 'UTC'
)`), icon, pack, nv(71), na(61)); err != nil {
		t.Fatal(err)
	}
	// A participant's icon snapshot.
	var conversationID objectids.ConversationID
	if err := pool.QueryRow(ctx, tq(`
INSERT INTO p_00000000000000000000000000000001.chat_conversations (name, author_id, source, created_at)
VALUES ('refs', '00000000-0000-0000-0000-000000000007', 'agent', now() AT TIME ZONE 'UTC') RETURNING id`)).Scan(&conversationID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, tq(`
WITH participant AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participants (uuid, entity_name, entity_meta)
    VALUES (gen_random_uuid(), 'application', jsonb_build_object('id', $3::text, 'project_id', $4::text))
    RETURNING id
)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT $1, participant.id, jsonb_build_object('icon_meta', jsonb_build_object('url', $2::text)), now() AT TIME ZONE 'UTC' FROM participant`),
		conversationID, url(1, file("c")), na(61).String(), pn(1).String()); err != nil {
		t.Fatal(err)
	}
	// A revision snapshot that a restore would bring back.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_lifecycle.version_revisions
	(tenant_project_id, application_id, application_version_id, revision, kind, snapshot, diff)
VALUES ($2, $3, $4, 1, 'baseline', jsonb_build_object('avatar_pack', jsonb_build_object('slots', jsonb_build_object('still', jsonb_build_object('url', $1::text)))), '[]'::jsonb)`,
		url(1, file("d")), pn(1), na(61), nv(71)); err != nil {
		t.Fatal(err)
	}

	repo, err := NewAgentMediaReferencesRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := repo.TenantProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) == 0 || projects[0] != objectids.ProjectIDFromTestNumber(1) {
		t.Fatalf("tenant projects = %v, want project 1 among them", projects)
	}
	referenced, err := repo.Referenced(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		AgentMediaReferenceKey(objectids.ProjectIDFromTestNumber(1), file("a")), // the live pack
		AgentMediaReferenceKey(objectids.ProjectIDFromTestNumber(7), file("b")), // another project's file, named by this one
		AgentMediaReferenceKey(objectids.ProjectIDFromTestNumber(1), file("c")), // a participant's snapshot
		AgentMediaReferenceKey(objectids.ProjectIDFromTestNumber(1), file("d")), // a revision
	} {
		if _, ok := referenced[key]; !ok {
			t.Errorf("%s is not in the reference set %v", key, referenced)
		}
	}
	if _, ok := referenced[AgentMediaReferenceKey(objectids.ProjectIDFromTestNumber(1), file("e"))]; ok {
		t.Fatal("an unnamed file is referenced")
	}
}
