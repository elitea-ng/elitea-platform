package repos

// ADR-0050 decision 7a and 7b (issue 1605): typed participants and message
// authors, addressees, visibility and cause (tenant/0162), as the
// migration's triggers stamp them and every read serves them.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func TestChatParticipantKindsStampedOnInsertAndServedByEveryRead(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewConversationsRepo(pool)
	ctx := context.Background()

	var conversationID, conversationUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'kinds', '00000000-0000-0000-0000-000000000007', 'agent', now() AT TIME ZONE 'UTC')
RETURNING id::text, id::text`).Scan(&conversationID, &conversationUUID); err != nil {
		t.Fatal(err)
	}
	participant := func(entityName string) objectids.ParticipantID {
		t.Helper()
		var id objectids.ParticipantID
		if err := pool.QueryRow(ctx, `
WITH participant AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
    VALUES (gen_random_uuid(), $1, '{"id": "00000000-0000-0000-0000-000000000042", "project_id": "00000000-0000-0000-0000-000000000001"}'::jsonb)
    RETURNING id
), mapping AS (
    INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
    SELECT $2, participant.id, '{}'::jsonb, now() AT TIME ZONE 'UTC' FROM participant
)
SELECT id FROM participant`, entityName, conversationID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	human, agent, toolkit := participant("user"), participant("application"), participant("toolkit")
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.chat_participant_mapping SET persona = '{"display_name":"Mira","role":"CI lead"}'
WHERE participant_id = $1`, agent); err != nil {
		t.Fatal(err)
	}
	group := func(author, sentTo objectids.ParticipantID, replyTo objectids.MessageID) (objectids.MessageID, string) {
		t.Helper()
		var id objectids.MessageID
		if err := pool.QueryRow(ctx, `
WITH grp AS (
    INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, author_participant_id, conversation_id, sent_to_id, reply_to_id, created_at)
    VALUES (gen_random_uuid(), $1, $2, NULLIF($3, '00000000-0000-0000-0000-000000000000'::uuid), NULLIF($4, '00000000-0000-0000-0000-000000000000'::uuid), now() AT TIME ZONE 'UTC')
    RETURNING id
), item AS (
    INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, item_type, order_index, message_group_id, created_at)
    SELECT gen_random_uuid(), 'text_message', 0, grp.id, now() AT TIME ZONE 'UTC' FROM grp
    RETURNING id
), text AS (
    INSERT INTO p_00000000000000000000000000000001.chat_messages_text (id, content) SELECT item.id, 'text' FROM item
)
SELECT id FROM grp`, author, conversationID, sentTo, replyTo).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id, id.String()
	}
	question, questionUUID := group(human, agent, objectids.MessageID{})
	_, answerUUID := group(agent, objectids.ParticipantID{}, question)
	group(toolkit, objectids.ParticipantID{}, objectids.MessageID{})

	type expected struct {
		kind, cause string
		addressedTo []objectids.ParticipantID
	}
	want := map[string]expected{
		questionUUID: {"human", "human_message", []objectids.ParticipantID{agent}},
		answerUUID:   {"agent", "human_message", []objectids.ParticipantID{}},
	}

	list, err := repo.ListMessages(ctx, "00000000-0000-0000-0000-000000000001", conversationUUID, wholeTranscript())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(list.Items))
	}
	for _, message := range list.Items {
		if message.Visibility != "all" || message.AddressedTo == nil || message.AuthorKind == nil {
			t.Fatalf("message %s: %+v", message.UUID, message)
		}
		expectation, ok := want[message.UUID]
		if !ok {
			// The toolkit-authored message speaks as an agent; nothing
			// started it that the trigger can name.
			if *message.AuthorKind != "agent" || message.Cause != nil {
				t.Fatalf("attachment-authored message: kind %v cause %v", *message.AuthorKind, message.Cause)
			}
			continue
		}
		if *message.AuthorKind != expectation.kind || message.Cause == nil || *message.Cause != expectation.cause ||
			!slices.Equal(message.AddressedTo, expectation.addressedTo) {
			t.Fatalf("message %s: kind %v cause %v addressed %v, want %+v",
				message.UUID, *message.AuthorKind, message.Cause, message.AddressedTo, expectation)
		}
	}

	single, err := repo.GetMessageByUUID(ctx, "00000000-0000-0000-0000-000000000001", questionUUID)
	if err != nil {
		t.Fatal(err)
	}
	if single["author_kind"] != "human" || single["cause"] != "human_message" || single["visibility"] != "all" ||
		!slices.Equal(single["addressed_to"].([]objectids.ParticipantID), []objectids.ParticipantID{agent}) {
		t.Fatalf("GetMessageByUUID = %v", single)
	}
	// A message is named by its canonical GUID only: upper case, a number and
	// other text find no message, and none of them is a server error.
	for _, spelling := range []string{strings.ToUpper(questionUUID), "7", "not-a-guid", questionUUID[:8]} {
		_, err := repo.GetMessageByUUID(ctx, "00000000-0000-0000-0000-000000000001", spelling)
		var apiErr *apierr.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("GetMessageByUUID(%q) = %v, want not found", spelling, err)
		}
	}
	groups, err := repo.ListMessageGroups(ctx, "00000000-0000-0000-0000-000000000001", conversationUUID, 10, "asc")
	if err != nil || len(groups) != 3 {
		t.Fatalf("ListMessageGroups = %v, %v", groups, err)
	}
	if groups[1]["author_kind"] != "agent" || groups[1]["visibility"] != "all" {
		t.Fatalf("ListMessageGroups answer = %v", groups[1])
	}

	participants, err := repo.ListParticipants(ctx, "00000000-0000-0000-0000-000000000001", conversationUUID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[objectids.ParticipantID]string{}
	for _, p := range participants {
		if p.Kind != nil {
			kinds[p.ID] = *p.Kind
		}
		if p.ID == agent && (p.Persona["display_name"] != "Mira" || p.Persona["role"] != "CI lead") {
			t.Fatalf("agent persona = %v", p.Persona)
		}
		if p.ID != agent && p.Persona != nil {
			t.Fatalf("participant %d has a persona: %v", p.ID, p.Persona)
		}
	}
	if kinds[human] != "human" || kinds[agent] != "agent" {
		t.Fatalf("kinds = %v", kinds)
	}
	if _, ok := kinds[toolkit]; ok {
		t.Fatalf("an attachment has a kind: %v", kinds)
	}

	// A writer that names one addressee gets the sent_to_id of this release.
	var sentTo *objectids.ParticipantID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, author_participant_id, conversation_id, addressed_to, visibility, created_at)
VALUES (gen_random_uuid(), $1, $2, ARRAY[$3::uuid], 'side', now() AT TIME ZONE 'UTC')
RETURNING sent_to_id`, agent, conversationID, human).Scan(&sentTo); err != nil {
		t.Fatal(err)
	}
	if sentTo == nil || *sentTo != human {
		t.Fatalf("sent_to_id = %v, want %d", sentTo, human)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, author_participant_id, conversation_id, visibility, created_at)
VALUES (gen_random_uuid(), $1, $2, 'loud', now() AT TIME ZONE 'UTC')`, agent, conversationID); err == nil {
		t.Fatal("an unknown visibility was stored")
	}
}
