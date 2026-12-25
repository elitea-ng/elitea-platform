package eliteacore_test

// FU-244, PLAN §8.8: a conversation runs an agent or pipeline participant as a
// root, so adding one and switching its version are refused when the saved
// composition breaks a bound (a cycle, more than 6 agent levels), with the
// typed composition refusal; nothing is written.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type composedVersion struct {
	app     objectids.ApplicationID
	version objectids.ApplicationVersionID
}

func seedComposedVersion(t *testing.T, pool *pgxpool.Pool, name string) composedVersion {
	t.Helper()
	var saved composedVersion
	if err := pool.QueryRow(context.Background(), `
WITH app AS (INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id)
INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, status, author_id, instructions, agent_type, created_at)
SELECT id, 'latest', 'draft', '00000000-0000-0000-0000-000000000001', 'work', 'agent', now() AT TIME ZONE 'UTC' FROM app RETURNING application_id, id`, name).Scan(&saved.app, &saved.version); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	return saved
}

// attachForTest writes the reference pair Main's attach writes.
func attachForTest(t *testing.T, pool *pgxpool.Pool, parent, child composedVersion, name string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
WITH tool AS (
  INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
  VALUES ($1, 'application', '', jsonb_build_object('application_id', $2::text, 'application_version_id', $3::text), '{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')
  RETURNING id)
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT $4, 'agent', tool.id, $5, now() AT TIME ZONE 'UTC' FROM tool`, name, child.app, child.version, parent.version, parent.app); err != nil {
		t.Fatalf("attach %s: %v", name, err)
	}
}

func participantBody(version composedVersion) map[string]any {
	return map[string]any{
		"entity_name":     "application",
		"entity_meta":     map[string]any{"id": version.app.String(), "name": "agent", "project_id": projectOf(1).String()},
		"entity_settings": map[string]any{"version_id": version.version.String()},
	}
}

func expectCompositionRefusal(t *testing.T, err error) {
	t.Helper()
	var api *apierr.APIError
	if !errors.As(err, &api) || api.Status != http.StatusBadRequest || api.Code != applicationcomposition.Code {
		t.Fatalf("err = %v", err)
	}
}

func TestAddingAParticipantWhoseCompositionBreaksABoundIsRefused(t *testing.T) {
	pool := newPublishCopyPool(t)
	repo := repos.NewConversationsRepo(pool)
	conversation := seedCompositionConversation(t, pool)
	ctx := context.Background()

	// Six levels: allowed.
	chain := make([]composedVersion, applicationcomposition.MaxAgentTiers)
	for i := range chain {
		chain[i] = seedComposedVersion(t, pool, fmt.Sprintf("Tier %d", i+1))
	}
	for i := 0; i+1 < len(chain); i++ {
		attachForTest(t, pool, chain[i], chain[i+1], fmt.Sprintf("Tier %d", i+2))
	}
	top, middle, leaf := chain[0], chain[1], chain[len(chain)-1]
	if _, err := repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{participantBody(top)}); err != nil {
		t.Fatalf("six agent levels must be addable: %v", err)
	}
	// Seven levels: refused, nothing mapped.
	root := seedComposedVersion(t, pool, "Root")
	attachForTest(t, pool, root, top, "Tier 1")
	_, err := repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{participantBody(root)})
	expectCompositionRefusal(t, err)
	// A cycle: refused.
	attachForTest(t, pool, leaf, top, "Top")
	_, err = repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{participantBody(middle)})
	expectCompositionRefusal(t, err)
	if !strings.Contains(err.Error(), "circular") {
		t.Fatalf("the refusal says circular: %v", err)
	}
	var mapped int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_participant_mapping m JOIN p_00000000000000000000000000000001.chat_participants p ON p.id = m.participant_id
		JOIN p_00000000000000000000000000000001.chat_conversations c ON c.id = m.conversation_id WHERE c.id::text = $1 AND p.entity_name = 'application'`, conversation).Scan(&mapped); err != nil {
		t.Fatal(err)
	}
	if mapped != 1 {
		t.Fatalf("only the valid participant is mapped, got %d", mapped)
	}
}

func TestSwitchingAParticipantToAVersionThatClosesACycleIsRefused(t *testing.T) {
	pool := newPublishCopyPool(t)
	repo := repos.NewConversationsRepo(pool)
	conversation := seedCompositionConversation(t, pool)
	ctx := context.Background()

	parent := seedComposedVersion(t, pool, "Parent")
	child := seedComposedVersion(t, pool, "Child")
	attachForTest(t, pool, parent, child, "Child")
	ids, err := repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{participantBody(child)})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	// A second version of the child whose attachment reaches back to that same
	// version: running it closes a cycle. (Reaching ANOTHER version of the same
	// agent is not a cycle: cycles are per version.)
	var cyclic composedVersion
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, status, author_id, instructions, agent_type, created_at)
		VALUES ($1, 'v2', 'draft', '00000000-0000-0000-0000-000000000001', 'work', 'agent', now() AT TIME ZONE 'UTC') RETURNING application_id, id`, child.app).Scan(&cyclic.app, &cyclic.version); err != nil {
		t.Fatal(err)
	}
	helper := seedComposedVersion(t, pool, "Helper")
	attachForTest(t, pool, cyclic, helper, "Helper")
	attachForTest(t, pool, helper, cyclic, "Child")
	participant := strconv.Itoa(ids[0])
	err = repo.UpdateEntitySettings(ctx, projectOf(1).String(), conversation, participant, map[string]any{"version_id": cyclic.version.String()})
	expectCompositionRefusal(t, err)
	var stored string
	if err := pool.QueryRow(ctx, `SELECT m.entity_settings->>'version_id' FROM p_00000000000000000000000000000001.chat_participant_mapping m WHERE m.participant_id = $1`, ids[0]).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != child.version.String() {
		t.Fatalf("a refused switch left version %v", stored)
	}
	// Switching back to a valid version is accepted.
	if err := repo.UpdateEntitySettings(ctx, projectOf(1).String(), conversation, participant, map[string]any{"version_id": child.version.String()}); err != nil {
		t.Fatalf("a valid switch: %v", err)
	}
}

func seedCompositionConversation(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var conversation string
	if err := pool.QueryRow(context.Background(), `
INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'composition', '00000000-0000-0000-0000-000000000007', 'agent', now() AT TIME ZONE 'UTC') RETURNING id::text`).Scan(&conversation); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	return conversation
}

// PLAN §8.8 (ad-hoc): a three-level agent is still addable (it is a valid root),
// and the participant read tells the list it runs only when selected: it does
// not fit one level below the chat model. A two-level agent fits.
func TestTheParticipantReadFlagsAnAgentThatRunsOnlyWhenSelected(t *testing.T) {
	pool := newPublishCopyPool(t)
	repo := repos.NewConversationsRepo(pool)
	conversation := seedCompositionConversation(t, pool)
	ctx := context.Background()

	chain := make([]composedVersion, applicationcomposition.MaxAgentTiers)
	chain[0] = seedComposedVersion(t, pool, "Top")
	for i := 1; i < len(chain)-2; i++ {
		chain[i] = seedComposedVersion(t, pool, fmt.Sprintf("Tier%d", i+1))
	}
	middle := seedComposedVersion(t, pool, "Middle")
	leaf := seedComposedVersion(t, pool, "Leaf")
	chain[len(chain)-2] = middle
	chain[len(chain)-1] = leaf
	for i := 0; i+1 < len(chain); i++ {
		attachForTest(t, pool, chain[i], chain[i+1], fmt.Sprintf("Child%d", i+1))
	}
	top := chain[0]
	if _, err := repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{participantBody(top), participantBody(middle), participantBody(leaf)}); err != nil {
		t.Fatalf("add: %v", err)
	}
	participants, err := repo.ListParticipants(ctx, projectOf(1).String(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]any{
		top.app.String():    {applicationcomposition.MaxAgentTiers, true},
		middle.app.String(): {2, true},
		leaf.app.String():   {1, false},
	}
	seen := 0
	for _, participant := range participants {
		id, _ := participant.EntityMeta["id"].(string)
		expected, ok := want[id]
		if participant.EntityName != "application" || !ok {
			continue
		}
		seen++
		if participant.Meta["agent_subtree_tiers"] != expected[0] || participant.Meta["is_container"] != expected[1] ||
			participant.Meta["max_agent_nesting_tiers"] != applicationcomposition.MaxAgentTiers {
			t.Fatalf("participant %v meta = %v, want tiers %v container %v", participant.EntityMeta["id"], participant.Meta, expected[0], expected[1])
		}
	}
	if seen != len(want) {
		t.Fatalf("saw %d of %d agent participants", seen, len(want))
	}
}

// Review items 3 and 5: participants are judged together, in participant
// order, against the chat model's shared hop budget; and a participant of
// another project (here the catalogue) is never judged on the conversation's
// own application that happens to carry the same ids.
func TestTheParticipantReadJudgesParticipantsTogetherAndOnlyInTheirOwnProject(t *testing.T) {
	pool := newPublishCopyPool(t)
	repo := repos.NewConversationsRepo(pool)
	conversation := seedCompositionConversation(t, pool)
	ctx := context.Background()

	wide := func(name string) composedVersion {
		root := seedComposedVersion(t, pool, name)
		for n := 0; n < 11; n++ {
			attachForTest(t, pool, root, seedComposedVersion(t, pool, fmt.Sprintf("%s leaf %d", name, n)), fmt.Sprintf("leaf %d", n))
		}
		return root
	}
	// 12 hops each below the chat model: two fit together, the third does not.
	first, second, third := wide("First"), wide("Second"), wide("Third")
	small := seedComposedVersion(t, pool, "Small")
	if _, err := repo.AddParticipants(ctx, projectOf(1).String(), conversation, []map[string]any{
		participantBody(first), participantBody(second), participantBody(third), participantBody(small),
	}); err != nil {
		t.Fatalf("add: %v", err)
	}
	// A catalogue participant whose ids collide with First: written directly,
	// as the catalogue project is not provisioned in this harness.
	if _, err := pool.Exec(ctx, `
WITH participant AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participants (uuid, entity_name, entity_meta, meta)
  VALUES (gen_random_uuid(), 'application', jsonb_build_object('id', $1::text, 'project_id', $4::text), '{"name": "Catalogue"}'::json)
  RETURNING id)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT c.id, participant.id, jsonb_build_object('version_id', $2::text), now() AT TIME ZONE 'UTC'
FROM participant, p_00000000000000000000000000000001.chat_conversations c WHERE c.id::text = $3`, first.app, first.version, conversation, projectOf(999).String()); err != nil {
		t.Fatal(err)
	}
	participants, err := repo.ListParticipants(ctx, projectOf(1).String(), conversation)
	if err != nil {
		t.Fatal(err)
	}
	tiers := map[string]any{}
	for _, participant := range participants {
		if participant.EntityName != "application" {
			continue
		}
		name, _ := participant.Meta["name"].(string)
		if participant.EntityMeta["project_id"] == projectOf(999).String() {
			name = "Catalogue"
		}
		tiers[name+fmt.Sprint(participant.EntityMeta["id"])] = participant.Meta["agent_subtree_tiers"]
	}
	// The read serves each agent's CURRENT application name (#2096), so the
	// participants are keyed by the names the fixtures gave their applications.
	key := func(name string, version composedVersion) string { return name + version.app.String() }
	want := map[string]any{
		key("First", first): 2, key("Second", second): 2, key("Third", third): applicationcomposition.MaxAgentTiers,
		key("Small", small): 1, key("Catalogue", first): nil,
	}
	for name, value := range want {
		if tiers[name] != value {
			t.Fatalf("agent_subtree_tiers = %v, want %v", tiers, want)
		}
	}
}
