package repos

// THE CONVERSATION SAYS ITS AGENT WAS WITHDRAWN (#972).
//
// The chat surface used to derive this on the client, from the agent's version
// LIST: a withdrawal reverts the published clone to a draft and renames it with
// a `-withdrawn-` marker, so `status != 'published' && name contains the
// marker` is a correct reading of what the server writes — and it is
// unreachable on the chat page, because the version list arrives only once a
// participant has been SELECTED, and opening a conversation selects nothing.
// For a participant bound into the public project it never arrives at all.
//
// So the conversation READ answers it, on the participant itself. These tests
// are against a REAL migrated database because the whole claim is about a join
// the client cannot perform: `meta.version_withdrawn` has to agree with what
// `api/v2/eliteacore.Unpublish` actually wrote to `application_versions`.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// ensureApplicationVersionPublicationColumns is kept for the callers: the
// converted tenant schema carries the name, status and meta columns this
// enrichment reads, so there is nothing to add.
func ensureApplicationVersionPublicationColumns(t *testing.T, repo *ConversationsRepo) {
	t.Helper()
}

// seedApplicationVersion inserts one agent with a version of the given name,
// status and meta, and answers the version's id, so a participant can be bound
// to it the way the attach path binds one.
func seedApplicationVersion(t *testing.T, repo *ConversationsRepo, name, status, meta string) string {
	t.Helper()
	agent := dbtest.On(repo.pool).SeedAgent(t, objectids.ProjectIDFromTestNumber(1), dbtest.AgentSeed{
		ID: objectids.ApplicationIDFromTestNumber(4242), Name: "withdrawn fixture", VersionName: name, Status: status,
	})
	if _, err := repo.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.application_versions SET meta = $2::jsonb WHERE id = $1::uuid`, agent.VersionID, meta); err != nil {
		t.Fatalf("seed application version meta: %v", err)
	}
	return agent.VersionID.String()
}

// participantPublication reads back the two enrichment keys for the single
// agent participant of a conversation.
func participantPublication(t *testing.T, repo *ConversationsRepo, conversationID string) map[string]any {
	t.Helper()
	items, err := repo.ListParticipants(context.Background(), "00000000-0000-0000-0000-000000000001", conversationID)
	if err != nil {
		t.Fatalf("list participants: %v", err)
	}
	for _, item := range items {
		if item.EntityName == participantEntityApplication {
			return item.Meta
		}
	}
	t.Fatalf("the conversation has no agent participant: %+v", items)
	return nil
}

func seedAgentParticipantAt(t *testing.T, repo *ConversationsRepo, versionID string) string {
	t.Helper()
	conversationID := seedConversation(t, repo)
	if err := repo.AddParticipant(context.Background(), "00000000-0000-0000-0000-000000000001", conversationID, map[string]any{
		"entity_name":     "application",
		"entity_meta":     map[string]any{"id": "00000000-0000-0000-0000-000000004242", "project_id": "00000000-0000-0000-0000-000000000001", "name": "Withdrawn fixture"},
		"entity_settings": map[string]any{"version_id": versionID},
	}); err != nil {
		t.Fatalf("attach agent participant: %v", err)
	}
	return conversationID
}

// A version the author withdrew: reverted to draft AND carrying the marker the
// rename writes. Both halves are required, which the next test pins.
func TestListParticipantsReportsAWithdrawnAgentVersion(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)

	versionID := seedApplicationVersion(t, repo,
		"rel420001"+withdrawnVersionNameMarker+"1", "draft", `{"withdrawn_from_name":"rel420001"}`)
	meta := participantPublication(t, repo, seedAgentParticipantAt(t, repo, versionID))

	if meta["version_withdrawn"] != true {
		t.Fatalf("a withdrawn version must be reported as withdrawn: %+v", meta)
	}
	if meta["version_status"] != "draft" {
		t.Fatalf("the raw status must travel beside the flag: %+v", meta)
	}
}

// THE HALF THAT KEEPS THE NOTICE OFF EVERY CONVERSATION IN THE PRODUCT.
//
// An ordinary private agent's version is a draft too. A signal that read
// `status != 'published'` alone would put "this agent has been unpublished" on
// essentially every conversation with a private agent — which is worse than the
// silence #972 is about, because it is confidently wrong.
func TestListParticipantsDoesNotCallAnOrdinaryDraftWithdrawn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)

	versionID := seedApplicationVersion(t, repo, "base", "draft", `{}`)
	meta := participantPublication(t, repo, seedAgentParticipantAt(t, repo, versionID))

	if meta["version_withdrawn"] != false {
		t.Fatalf("an ordinary draft is not a withdrawal: %+v", meta)
	}
	if meta["version_status"] != "draft" {
		t.Fatalf("the raw status must travel beside the flag: %+v", meta)
	}
}

// A version still in the catalogue is resolved and NOT withdrawn — the key is
// present and false, which is what lets the client tell this apart from "not
// resolved".
func TestListParticipantsReportsAPublishedAgentVersionAsLive(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)

	versionID := seedApplicationVersion(t, repo, "rel420002", "published", `{}`)
	meta := participantPublication(t, repo, seedAgentParticipantAt(t, repo, versionID))

	if meta["version_withdrawn"] != false {
		t.Fatalf("a published version is not withdrawn: %+v", meta)
	}
	if meta["version_status"] != "published" {
		t.Fatalf("version_status = %v, want published", meta["version_status"])
	}
}

// A version that is GONE is a DIFFERENT state with its own reader
// (`isActiveParticipantVersionMissing`). Announcing `version_withdrawn: false`
// for it would say "resolved, still published" about a version that does not
// exist; announcing `true` would put the wrong sentence on screen. The honest
// answer is to say nothing, so the keys must be ABSENT.
func TestListParticipantsSaysNothingAboutAVersionThatIsGone(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)

	ensureApplicationCompositionColumns(t, repo)
	meta := participantPublication(t, repo, seedAgentParticipantAt(t, repo, objectids.ApplicationVersionIDFromTestNumber(987_654_321).String()))

	if _, present := meta["version_withdrawn"]; present {
		t.Fatalf("a version that does not exist must leave the key absent: %+v", meta)
	}
	if _, present := meta["version_status"]; present {
		t.Fatalf("a version that does not exist must leave the key absent: %+v", meta)
	}
}

// The marker this package matches on is the one the WITHDRAWAL writes.
//
// `withdrawnVersionNameMarker` is a copy: the writer's own constant
// (`api/v2/eliteacore.withdrawnNameMarker`) is unexported in a package this one
// must not import. A copy that silently drifts is how a correct-looking
// enrichment stops matching anything, so the two are pinned by reading the
// writer's source. This is not an integration test and needs no database.
func TestWithdrawnVersionNameMarkerMatchesTheWriter(t *testing.T) {
	const writer = "../../../api/v2/eliteacore/unpublish_name_release.go"
	source, err := os.ReadFile(writer)
	if err != nil {
		t.Fatalf("read %s: %v", writer, err)
	}
	want := `const withdrawnNameMarker = "` + withdrawnVersionNameMarker + `"`
	if !strings.Contains(string(source), want) {
		t.Fatalf("%s no longer declares %s — this package's copy of the marker has drifted", writer, want)
	}
}

// #2096 / #2118: a participant stores the name its agent had when it was
// attached, so renaming the agent afterwards left the chat rail and the
// message captions on the creation name. The read overlays the application's
// CURRENT name, for an agent of the conversation's own project.
func TestListParticipantsServesTheAgentsCurrentName(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	ctx := context.Background()

	versionID := seedApplicationVersion(t, repo, "base", "draft", `{}`)
	applicationID := objectids.ApplicationIDFromTestNumber(4243).String()

	// Attached while the application is still unknown to the schema (as the
	// sibling fixtures do), then renamed: the participant row keeps the name
	// it was attached with.
	conversationID := seedConversation(t, repo)
	if err := repo.AddParticipant(ctx, "00000000-0000-0000-0000-000000000001", conversationID, map[string]any{
		"entity_name":     "application",
		"entity_meta":     map[string]any{"id": applicationID, "project_id": "00000000-0000-0000-0000-000000000001", "name": "Creation name"},
		"entity_settings": map[string]any{"version_id": versionID},
	}); err != nil {
		t.Fatalf("attach agent participant: %v", err)
	}
	if _, err := repo.pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ($1::uuid, 'Renamed agent', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	if _, err := repo.pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET application_id = $1::uuid WHERE id = $2::uuid`, applicationID, versionID); err != nil {
		t.Fatalf("bind version to application: %v", err)
	}

	items, err := repo.ListParticipants(ctx, "00000000-0000-0000-0000-000000000001", conversationID)
	if err != nil {
		t.Fatalf("list participants: %v", err)
	}
	for _, item := range items {
		if item.EntityName != participantEntityApplication {
			continue
		}
		if item.EntityMeta["name"] != "Renamed agent" || item.Meta["name"] != "Renamed agent" {
			t.Fatalf("the participant must carry the agent's current name: entity_meta=%v meta=%v", item.EntityMeta, item.Meta)
		}
		return
	}
	t.Fatalf("no agent participant in %+v", items)
}
