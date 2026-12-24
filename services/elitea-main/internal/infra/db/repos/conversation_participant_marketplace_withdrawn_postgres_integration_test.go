package repos

// A MARKETPLACE AGENT'S CONVERSATION SAYS ITS AGENT WAS UNPUBLISHED (issue 3438).
//
// "Try in chat" binds the participant to the PUBLIC project's twin of the
// agent (`entity_meta.project_id` = the public project, `version_id` = the
// twin's version). The withdrawn check used to read that version id in the
// CONVERSATION's schema, where it is either missing or an unrelated version
// with the same serial, and Unpublish deletes the twin outright
// (api/v2/eliteacore.removeCatalogTwins). Either way the participant read
// `version_withdrawn: false` or nothing, so the chat showed no notice and kept
// the composer enabled.
//
// Two tenant schemas: p_00000000000000000000000000000001 is the public project (publicproject.Default) and
// p_00000000000000000000000000000021 holds the conversation, as in the report.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"strconv"
	"testing"
)

const marketplaceConversationProject = "21"

// seedMarketplaceConversationTenant creates p_00000000000000000000000000000021 with the chat and agent
// tables this read touches, shaped like p_00000000000000000000000000000001's.
func seedMarketplaceConversationTenant(t *testing.T, repo *ConversationsRepo) {
	t.Helper()
	ensureApplicationVersionPublicationColumns(t, repo)
	if _, err := repo.pool.Exec(context.Background(), `
CREATE SCHEMA p_00000000000000000000000000000021;
CREATE TABLE p_00000000000000000000000000000021.chat_conversations (LIKE p_00000000000000000000000000000001.chat_conversations INCLUDING ALL);
CREATE TABLE p_00000000000000000000000000000021.chat_participants (LIKE p_00000000000000000000000000000001.chat_participants INCLUDING ALL);
CREATE TABLE p_00000000000000000000000000000021.chat_participant_mapping (LIKE p_00000000000000000000000000000001.chat_participant_mapping INCLUDING ALL);
CREATE TABLE p_00000000000000000000000000000021.application_versions (LIKE p_00000000000000000000000000000001.application_versions INCLUDING DEFAULTS);
CREATE TABLE p_00000000000000000000000000000021.applications (LIKE p_00000000000000000000000000000001.applications INCLUDING DEFAULTS);`); err != nil {
		t.Fatalf("create the conversation's tenant schema: %v", err)
	}
}

// seedVersionIn inserts one version with an explicit id into a schema, so two
// schemas can hold the same serial, and names its application.
func seedVersionIn(t *testing.T, repo *ConversationsRepo, s string, versionID, applicationID int64, applicationName, name, status string) {
	t.Helper()
	ctx := context.Background()
	if _, err := repo.pool.Exec(ctx, `INSERT INTO `+s+`.applications (id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, applicationID, applicationName); err != nil {
		t.Fatalf("seed application in %s: %v", s, err)
	}
	if _, err := repo.pool.Exec(ctx, `INSERT INTO `+s+`.application_versions (id, application_id, name, status, meta)
VALUES ($1, $2, $3, $4, '{}'::jsonb)`, versionID, applicationID, name, status); err != nil {
		t.Fatalf("seed version in %s: %v", s, err)
	}
}

// seedMarketplaceParticipant creates a conversation in p_00000000000000000000000000000021 with one agent
// participant bound to project participantProject at versionID, the way
// "Try in chat" binds it.
func seedMarketplaceParticipant(t *testing.T, repo *ConversationsRepo, participantProject string, applicationID, versionID int64) string {
	t.Helper()
	ctx := context.Background()
	var conversationID, participantID int64
	if err := repo.pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000021.chat_conversations (uuid, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'marketplace', 7, 'elitea', now() AT TIME ZONE 'UTC')
RETURNING id`).Scan(&conversationID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	if err := repo.pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000021.chat_participants (uuid, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), 'application',
        jsonb_build_object('id', $1::int, 'project_id', $2::text, 'name', 'Marketplace agent'),
        '{"name":"Marketplace agent"}'::json)
RETURNING id`, applicationID, participantProject).Scan(&participantID); err != nil {
		t.Fatalf("seed participant: %v", err)
	}
	if _, err := repo.pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000021.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
VALUES ($1, $2, jsonb_build_object('version_id', $3::text), now() AT TIME ZONE 'UTC')`,
		conversationID, participantID, strconv.FormatInt(versionID, 10)); err != nil {
		t.Fatalf("seed participant mapping: %v", err)
	}
	return strconv.FormatInt(conversationID, 10)
}

func marketplaceParticipant(t *testing.T, repo *ConversationsRepo, conversationID string) (meta, entityMeta map[string]any) {
	t.Helper()
	items, err := repo.ListParticipants(context.Background(), marketplaceConversationProject, conversationID)
	if err != nil {
		t.Fatalf("list participants: %v", err)
	}
	for _, item := range items {
		if item.EntityName == participantEntityApplication {
			return item.Meta, item.EntityMeta
		}
	}
	t.Fatalf("the conversation has no agent participant: %+v", items)
	return nil, nil
}

// The report's case: Unpublish removed the public twin. The conversation's own
// project happens to hold an ordinary draft under the same version id, which
// is what the old read found ("version_status: draft, version_withdrawn:
// false").
func TestListParticipantsReportsARemovedMarketplaceTwinAsWithdrawn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	seedMarketplaceConversationTenant(t, repo)

	const versionID, twinApplicationID = 910001, 920001
	seedVersionIn(t, repo, "p_00000000000000000000000000000021", versionID, 930001, "Local agent", "base", "draft")
	conversationID := seedMarketplaceParticipant(t, repo, "1", twinApplicationID, versionID)

	meta, _ := marketplaceParticipant(t, repo, conversationID)
	if meta["version_withdrawn"] != true {
		t.Fatalf("a Marketplace agent whose twin Unpublish removed must read as withdrawn: %+v", meta)
	}
	if _, present := meta["version_status"]; present {
		t.Fatalf("there is no twin row to read a status from: %+v", meta)
	}
}

// A live Marketplace agent is read in the public schema: published, not
// withdrawn, even though the conversation's project holds a withdrawn-looking
// version of another agent under the same id, and it never takes that
// version's application name.
func TestListParticipantsReadsAMarketplaceAgentInThePublicSchema(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	seedMarketplaceConversationTenant(t, repo)

	const versionID, twinApplicationID = 910002, 920002
	seedVersionIn(t, repo, "p_00000000000000000000000000000001", versionID, twinApplicationID, "Marketplace agent", "rel1", "published")
	seedVersionIn(t, repo, "p_00000000000000000000000000000021", versionID, 930002, "Local impostor", "rel1"+withdrawnVersionNameMarker+"1", "draft")
	conversationID := seedMarketplaceParticipant(t, repo, "1", twinApplicationID, versionID)

	meta, entityMeta := marketplaceParticipant(t, repo, conversationID)
	if meta["version_withdrawn"] != false || meta["version_status"] != "published" {
		t.Fatalf("a published Marketplace twin is live: %+v", meta)
	}
	if meta["name"] == "Local impostor" || entityMeta["name"] == "Local impostor" {
		t.Fatalf("a Marketplace participant took the name of a same-id version of the conversation's project: meta=%v entity_meta=%v", meta, entityMeta)
	}
}

// A participant of a third project is not read in the conversation's schema
// (nor in its own): the keys stay absent rather than describe a same-id
// version of some other agent.
func TestListParticipantsDoesNotReadAnotherProjectsVersionInTheConversationSchema(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	seedMarketplaceConversationTenant(t, repo)

	const versionID = 910003
	seedVersionIn(t, repo, "p_00000000000000000000000000000021", versionID, 930003, "Local impostor", "rel1"+withdrawnVersionNameMarker+"1", "draft")
	conversationID := seedMarketplaceParticipant(t, repo, "33", 940003, versionID)

	meta, entityMeta := marketplaceParticipant(t, repo, conversationID)
	if _, present := meta["version_withdrawn"]; present {
		t.Fatalf("another project's participant must not read this project's version: %+v", meta)
	}
	if _, present := meta["version_status"]; present {
		t.Fatalf("another project's participant must not read this project's version: %+v", meta)
	}
	if entityMeta["name"] != "Marketplace agent" {
		t.Fatalf("the participant keeps its own name: %+v", entityMeta)
	}
}

// A twin row of ANOTHER application is not this participant's version: the
// keys stay absent rather than read as a removed twin (withdrawn), which would
// disable a live chat.
func TestListParticipantsLeavesAMarketplaceVersionOfAnotherApplicationUnresolved(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	seedMarketplaceConversationTenant(t, repo)

	const versionID = 910004
	seedVersionIn(t, repo, "p_00000000000000000000000000000001", versionID, 920004, "Other twin", "rel1", "published")
	conversationID := seedMarketplaceParticipant(t, repo, "1", 920099, versionID)

	meta, _ := marketplaceParticipant(t, repo, conversationID)
	if _, present := meta["version_withdrawn"]; present {
		t.Fatalf("a version of another application must leave the key absent: %+v", meta)
	}
}

// A participant whose project_id is not a number keeps the older reading in
// the conversation's own schema.
func TestListParticipantsReadsAnUnparsableProjectInTheConversationSchema(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	seedMarketplaceConversationTenant(t, repo)

	const versionID, applicationID = 910005, 930005
	seedVersionIn(t, repo, "p_00000000000000000000000000000021", versionID, applicationID, "Local agent", "rel1"+withdrawnVersionNameMarker+"1", "draft")
	conversationID := seedMarketplaceParticipant(t, repo, "not-a-project", applicationID, versionID)

	meta, _ := marketplaceParticipant(t, repo, conversationID)
	if meta["version_withdrawn"] != true || meta["version_status"] != "draft" {
		t.Fatalf("an unparsable project_id must be read in the conversation's schema: %+v", meta)
	}
}
