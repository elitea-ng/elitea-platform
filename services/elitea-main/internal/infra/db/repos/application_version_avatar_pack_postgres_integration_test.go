package repos

// ADR-0050 decision 6 (issue 1619): tenant/0165's avatar_pack column round
// trips through the version reads and writes, and an agent participant's
// persona carries its version's pack on the participants read. Against real
// PostgreSQL, because each path is a hand-written query a fake cannot check.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

func TestAvatarPackRoundTripsAndReachesTheParticipantPersona(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	ctx := context.Background()
	still := "/api/v2/agent_media/" + objectids.ProjectIDFromTestNumber(1).String() + "/" + strings.Repeat("ab", 32) + ".png"
	pack := `{"schema":"elitea.avatar_pack/v1","slots":{"still":{"url":"` + still + `","media_type":"image/png"}}}`

	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000061', 'Avatar Agent', 'fixture', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.application_versions (
    id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at
) VALUES (
    '00000000-0000-0000-0000-000000000071', '00000000-0000-0000-0000-000000000061', 'base', 'draft', '00000000-0000-0000-0000-000000000011',
    '{}'::jsonb, '', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'
)`); err != nil {
		t.Fatal(err)
	}

	apps := NewApplicationsRepo(pool)
	if _, err := apps.UpdateVersion(ctx, objectids.ProjectIDFromTestNumber(1).String(), objectids.ApplicationIDFromTestNumber(61).String(), objectids.ApplicationVersionIDFromTestNumber(71).String(), applications.Version{
		AvatarPack: json.RawMessage(pack),
		Present:    applications.VersionFieldSet{AvatarPack: true},
	}); err != nil {
		t.Fatalf("update version: %v", err)
	}
	version, err := apps.GetVersion(ctx, objectids.ProjectIDFromTestNumber(1).String(), objectids.ApplicationIDFromTestNumber(61).String(), objectids.ApplicationVersionIDFromTestNumber(71).String())
	if err != nil {
		t.Fatalf("get version: %v", err)
	}
	var stored map[string]any
	if err := json.Unmarshal(version.AvatarPack, &stored); err != nil || stored["schema"] != "elitea.avatar_pack/v1" {
		t.Fatalf("stored pack = %s (%v)", version.AvatarPack, err)
	}

	var conversationID objectids.ConversationID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'avatar', '00000000-0000-0000-0000-000000000007', 'agent', now() AT TIME ZONE 'UTC') RETURNING id`).Scan(&conversationID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
WITH participant AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participants (uuid, entity_name, entity_meta)
    VALUES (gen_random_uuid(), 'application', '{"id": "00000000-0000-0000-0000-000000000061", "project_id": "00000000-0000-0000-0000-000000000001"}'::jsonb)
    RETURNING id
)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT $1, participant.id, '{"version_id": "00000000-0000-0000-0000-000000000071"}'::jsonb, now() AT TIME ZONE 'UTC' FROM participant`, conversationID); err != nil {
		t.Fatal(err)
	}
	// A participant of another project bound to the same version id is a
	// different agent: it must not get this version's pack.
	if _, err := pool.Exec(ctx, `
WITH participant AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participants (uuid, entity_name, entity_meta)
    VALUES (gen_random_uuid(), 'application', '{"id": "00000000-0000-0000-0000-000000000061", "project_id": "00000000-0000-0000-0000-000000000002"}'::jsonb)
    RETURNING id
)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT $1, participant.id, '{"version_id": "00000000-0000-0000-0000-000000000071"}'::jsonb, now() AT TIME ZONE 'UTC' FROM participant`, conversationID); err != nil {
		t.Fatal(err)
	}

	// A participant of THIS project whose agent is another application, bound
	// (wrongly) to version 71: the version is not its agent's, so no pack
	// (#1856 keeps the same-application guard through the fold).
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000062', 'Other Agent', 'fixture', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
WITH participant AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participants (uuid, entity_name, entity_meta)
    VALUES (gen_random_uuid(), 'application', '{"id": "00000000-0000-0000-0000-000000000062", "project_id": "00000000-0000-0000-0000-000000000001"}'::jsonb)
    RETURNING id
)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT $1, participant.id, '{"version_id": "00000000-0000-0000-0000-000000000071"}'::jsonb, now() AT TIME ZONE 'UTC' FROM participant`, conversationID); err != nil {
		t.Fatal(err)
	}

	participants, err := NewConversationsRepo(pool).ListParticipants(ctx, objectids.ProjectIDFromTestNumber(1).String(), conversationID.String())
	if err != nil {
		t.Fatalf("list participants: %v", err)
	}
	if len(participants) != 3 {
		t.Fatalf("participants = %d", len(participants))
	}
	var local, foreign, otherApplication conversations.Participant
	for _, participant := range participants {
		project, _ := objectids.Param[objectids.ProjectID](fmt.Sprint(participant.EntityMeta["project_id"]))
		application, _ := objectids.Param[objectids.ApplicationID](fmt.Sprint(participant.EntityMeta["id"]))
		switch {
		case project == objectids.ProjectIDFromTestNumber(2):
			foreign = participant
		case application == objectids.ApplicationIDFromTestNumber(62):
			otherApplication = participant
		default:
			local = participant
		}
	}
	if _, ok := foreign.Persona["avatar_pack_v1"]; ok {
		t.Fatalf("another project's participant got this project's pack: %v", foreign.Persona)
	}
	if _, ok := otherApplication.Persona["avatar_pack_v1"]; ok {
		t.Fatalf("another application's participant got this version's pack: %v", otherApplication.Persona)
	}
	// One read answers both: the publication status beside the pack.
	if local.Meta["version_status"] != "draft" {
		t.Fatalf("meta.version_status = %v, want draft in the same read", local.Meta["version_status"])
	}
	got, _ := local.Persona["avatar_pack_v1"].(map[string]any)
	slots, _ := got["slots"].(map[string]any)
	stillSlot, _ := slots["still"].(map[string]any)
	if stillSlot["url"] != still {
		t.Fatalf("persona.avatar_pack_v1 = %v", local.Persona)
	}
	// Contract 1.49 (#1881): the reserved string key never carries the object.
	if _, ok := local.Persona["avatar_pack"]; ok {
		t.Fatalf("the deprecated persona.avatar_pack was served: %v", local.Persona)
	}

	// Cleared: the next read carries no pack.
	if _, err := apps.UpdateVersion(ctx, objectids.ProjectIDFromTestNumber(1).String(), objectids.ApplicationIDFromTestNumber(61).String(), objectids.ApplicationVersionIDFromTestNumber(71).String(), applications.Version{Present: applications.VersionFieldSet{AvatarPack: true}}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	participants, err = NewConversationsRepo(pool).ListParticipants(ctx, objectids.ProjectIDFromTestNumber(1).String(), conversationID.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, participant := range participants {
		if _, ok := participant.Persona["avatar_pack_v1"]; ok {
			t.Fatalf("a cleared pack still reached the persona: %v", participant.Persona)
		}
	}
}
