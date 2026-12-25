package repos

// ADR-0050 decision 9a (issue 1603): only the reader's own answers are
// `assistant` in the history projection.
//
// Before, every non-user author was an unnamed `assistant`, so in a
// conversation with several agents the agent being asked took a peer's words
// for its own. A peer agent's message, and a message by a person other than
// the one asking, is now user-role and carries its author in
// `additional_kwargs.elitea_author`; the worker frames it as a labelled,
// untrusted message.

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextview"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestPostgresChatHistoryLabelsPeersAndKeepsOnlyTheReadersAnswersAsAssistant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)

	if _, err := tx.Exec(t.Context(), `
INSERT INTO chat_participants (id, entity_name, entity_meta, meta) VALUES
    ('00000000-0000-0000-0000-000000000026', 'application', '{"id":"00000000-0000-0000-0000-000000000032","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, '{"name":"CI Doctor"}'::json),
    ('00000000-0000-0000-0000-000000000027', 'user', '{"id":"00000000-0000-0000-0000-000000000012"}'::jsonb, '{"user_name":"Sam"}'::json);
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000026', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000027', '{}'::jsonb, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}
	// The asker's question, a peer's answer to it, another person's message
	// and the reader's answer to that one, in that order.
	question := insertPostgresHistoryGroup(t, tx, 1603001, 20, 0, "why is CI red?", 4)
	insertPostgresHistoryGroup(t, tx, 1603002, 26, question, "Step 3 failed.", 3)
	other := insertPostgresHistoryGroup(t, tx, 1603003, 27, 0, "can you fix it?", 2)
	insertPostgresHistoryGroup(t, tx, 1603004, 21, other, "On it.", 1)

	history := resolvePostgresApplicationChatHistory(
		t, queries, mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031"),
		"50000000-0000-4000-8000-000000001603",
	)
	if len(history) != 4 {
		t.Fatalf("history=%+v", history)
	}
	want := []struct {
		role, text, kind, name string
	}{
		{"user", "why is CI red?", "", ""},
		{"user", "Step 3 failed.", "agent", "CI Doctor"},
		{"user", "can you fix it?", "person", "Sam"},
		{"assistant", "On it.", "", ""},
	}
	for index, expected := range want {
		group := history[index]
		if group.Role != expected.role || len(group.Content) != 1 ||
			group.Content[0]["text"] != expected.text {
			t.Fatalf("history[%d]=%+v", index, group)
		}
		if expected.kind == "" {
			if len(group.AdditionalKwargs) != 0 {
				t.Fatalf("history[%d] additional_kwargs=%+v", index, group.AdditionalKwargs)
			}
			continue
		}
		author, ok := group.AdditionalKwargs["elitea_author"].(map[string]any)
		if !ok || len(group.AdditionalKwargs) != 1 || len(author) != 4 ||
			author["kind"] != expected.kind || author["name"] != expected.name {
			t.Fatalf("history[%d] additional_kwargs=%+v", index, group.AdditionalKwargs)
		}
		// ADR-0058 E1.18a (#2566): the source record is the message group,
		// and neither a peer agent nor another person is the asking user.
		if author["record"] != objectids.MessageIDFromTestNumber(uint64(1603001+index)).String() || author["author_is_actor"] != false {
			t.Fatalf("history[%d] author marks=%+v", index, author)
		}
	}
}

// insertPostgresHistoryGroup writes one completed message group with one text
// item, `minutesAgo` minutes in the past, and returns its id. replyTo 0 means
// none.
func insertPostgresHistoryGroup(
	t *testing.T,
	tx pgx.Tx,
	id, author, replyTo uint64,
	text string,
	minutesAgo int,
) uint64 {
	t.Helper()
	return insertPostgresHistoryGroupIn(t, tx, continuationConversationID, id, author, replyTo, text, minutesAgo)
}

// messageOrNone is the message with the test number id, or none for 0.
func messageOrNone(id uint64) objectids.MessageID {
	if id == 0 {
		return objectids.MessageID{}
	}
	return objectids.MessageIDFromTestNumber(id)
}

// insertPostgresHistoryGroupIn is insertPostgresHistoryGroup in conversation
// `conversation`.
func insertPostgresHistoryGroupIn(
	t *testing.T,
	tx pgx.Tx,
	conversation objectids.ConversationID,
	id, author, replyTo uint64,
	text string,
	minutesAgo int,
) uint64 {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
WITH message_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, reply_to_id, meta,
        is_streaming, created_at
    ) VALUES (
        $1, $2, $6, NULLIF($3, '00000000-0000-0000-0000-000000000000'::uuid), '{}'::jsonb, FALSE,
        (statement_timestamp() AT TIME ZONE 'UTC') - make_interval(mins => $5)
    )
    RETURNING id, created_at
), message_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    SELECT gen_random_uuid(), 'text_message', 0, '{}'::jsonb, message_group.id,
           message_group.created_at
    FROM message_group
    RETURNING id
)
INSERT INTO chat_messages_text (id, content)
SELECT message_item.id, $4 FROM message_item`, objectids.MessageIDFromTestNumber(id), objectids.ParticipantIDFromTestNumber(author),
		messageOrNone(replyTo), text, minutesAgo, conversation); err != nil {
		t.Fatal(err)
	}
	return id
}

// The ad-hoc projection is a separate copy of the same SQL: a model chat
// with an agent participant labels that agent's answers too.
func TestPostgresAdhocChatHistoryLabelsAnAgentParticipantsAnswer(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)

	// Conversation 2: the asker (20), the model chat (23, `dummy`) and
	// `leaf-agent` (30), a named agent participant.
	question := insertPostgresHistoryGroupIn(t, tx, continuationAdhocChatID, 1603011, 20, 0, "check the build", 3)
	insertPostgresHistoryGroupIn(t, tx, continuationAdhocChatID, 1603012, 30, question, "It is green.", 2)
	insertPostgresHistoryGroupIn(t, tx, continuationAdhocChatID, 1603013, 23, question, "Confirmed.", 1)

	target, err := queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: pgtype.UUID{}, ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID:     mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000001611"),
			ConversationID: pgConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")),
		},
	)
	if err != nil {
		t.Fatalf("resolve ad-hoc turn: %v", err)
	}
	var history []postgresHistoryGroup
	if err := json.Unmarshal([]byte(target.ChatHistoryJson), &history); err != nil {
		t.Fatalf("decode %s: %v", target.ChatHistoryJson, err)
	}
	if len(history) != 3 || history[0].Role != "user" || len(history[0].AdditionalKwargs) != 0 ||
		history[1].Role != "user" || history[2].Role != "assistant" ||
		len(history[2].AdditionalKwargs) != 0 {
		t.Fatalf("history=%s", target.ChatHistoryJson)
	}
	author, _ := history[1].AdditionalKwargs["elitea_author"].(map[string]any)
	if author["kind"] != "agent" || author["name"] != "leaf-agent" ||
		author["record"] != objectids.MessageIDFromTestNumber(1603012).String() || author["author_is_actor"] != false {
		t.Fatalf("peer=%+v", history[1].AdditionalKwargs)
	}
}

// ADR-0050 decision 9c (#1603): every history entry is named by its message
// and marked when it is the reader's own, so the worker can append the rest
// to the reader's durable session once.
func TestPostgresChatHistoryRefsNameEveryEntryAndMarkTheReadersOwn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)
	if _, err := tx.Exec(t.Context(), `
INSERT INTO chat_participants (id, entity_name, entity_meta, meta) VALUES
    ('00000000-0000-0000-0000-000000000026', 'application', '{"id":"00000000-0000-0000-0000-000000000032","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, '{"name":"CI Doctor"}'::json),
    ('00000000-0000-0000-0000-000000000027', 'user', '{"id":"00000000-0000-0000-0000-000000000012"}'::jsonb, '{"user_name":"Sam"}'::json);
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000026', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000027', '{}'::jsonb, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}
	// A question to the reader (21), its answer, and a question to the peer
	// (26) with the peer's answer.
	toReader := insertPostgresHistoryGroup(t, tx, 1603021, 20, 0, "why is CI red?", 4)
	insertPostgresHistoryGroup(t, tx, 1603022, 21, toReader, "Step 3 failed.", 3)
	toPeer := insertPostgresHistoryGroup(t, tx, 1603023, 20, 0, "can you fix it?", 2)
	insertPostgresHistoryGroup(t, tx, 1603024, 26, toPeer, "Fixed.", 1)
	// Another person's turn with the reader lives in that person's session,
	// not the asker's: it is not the reader's own here.
	fromSam := insertPostgresHistoryGroup(t, tx, 1603025, 27, 0, "and the docs?", 1)
	insertPostgresHistoryGroup(t, tx, 1603026, 21, fromSam, "Also fixed.", 0)
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group SET sent_to_id = CASE id WHEN '00000000-0000-0000-0000-000001603023' THEN '00000000-0000-0000-0000-000000000026'::uuid ELSE '00000000-0000-0000-0000-000000000021'::uuid END
WHERE id IN ('00000000-0000-0000-0000-000001603021', '00000000-0000-0000-0000-000001603023', '00000000-0000-0000-0000-000001603025')`); err != nil {
		t.Fatal(err)
	}
	target, err := queries.ResolveCurrentApplicationTurn(t.Context(), sqlcgen.ResolveCurrentApplicationTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		QuestionID:     mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000001604"),
		ConversationID: pgConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")),
	})
	if err != nil {
		t.Fatalf("resolve application turn: %v", err)
	}
	refs, err := agentexecutionapp.DecodeChatHistoryRefs(
		json.RawMessage(target.ChatHistoryJson), json.RawMessage(target.ChatHistoryRefsJson))
	if err != nil {
		t.Fatalf("decode refs %s: %v", target.ChatHistoryRefsJson, err)
	}
	var uuids []string
	if err := tx.QueryRow(t.Context(), `
SELECT array_agg(id::text ORDER BY seq) FROM chat_message_group
WHERE id BETWEEN '00000000-0000-0000-0000-000001603021' AND '00000000-0000-0000-0000-000001603026'`).Scan(&uuids); err != nil {
		t.Fatal(err)
	}
	own := []bool{true, true, false, false, false, false}
	if len(refs) != 6 {
		t.Fatalf("refs=%+v", refs)
	}
	for index, ref := range refs {
		if ref.MessageID != uuids[index] || ref.ReadersOwn != own[index] {
			t.Fatalf("refs[%d]=%+v, want %s own=%v", index, ref, uuids[index], own[index])
		}
	}
}

// ADR-0050 decision 9 (#1609): the facts the reader's view is filtered on,
// in the three-agent fixture. Reader 21 joined after the person's first
// question; Planner (26) and Coder (28) talk on the side; then Coder asks
// the reader on the side and the reader answers. The projection never
// carries tool or thinking content, and once the reader's filter drops the
// foreign side thread nothing of Planner's or Coder's activity with each
// other reaches it.
func TestPostgresChatHistoryRefsCarryTheReadersViewFacts(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)
	if _, err := tx.Exec(t.Context(), `
INSERT INTO chat_participants (id, entity_name, entity_meta, meta) VALUES
    ('00000000-0000-0000-0000-000000000026', 'application', '{"id":"00000000-0000-0000-0000-000000000032","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, '{"name":"Planner"}'::json),
    ('00000000-0000-0000-0000-000000000028', 'application', '{"id":"00000000-0000-0000-0000-000000000033","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, '{"name":"Coder"}'::json);
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000026', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000028', '{}'::jsonb, now() AT TIME ZONE 'UTC');
UPDATE chat_participant_mapping
SET created_at = (statement_timestamp() AT TIME ZONE 'UTC') - interval '330 seconds',
    entity_settings = entity_settings || '{"context_history":"since_joined"}'::jsonb
WHERE conversation_id = '10000000-0000-4000-8000-000000000031' AND participant_id = '00000000-0000-0000-0000-000000000021';`); err != nil {
		t.Fatal(err)
	}
	question := insertPostgresHistoryGroup(t, tx, 1609001, 20, 0, "plan the release", 6)
	insertPostgresHistoryGroup(t, tx, 1609002, 21, question, "Three steps.", 5)
	foreign := insertPostgresHistoryGroup(t, tx, 1609003, 26, 0, "can you code step 1?", 4)
	insertPostgresHistoryGroup(t, tx, 1609004, 28, foreign, "Done.", 3)
	party := insertPostgresHistoryGroup(t, tx, 1609005, 28, 0, "is step 2 tests?", 2)
	insertPostgresHistoryGroup(t, tx, 1609006, 21, party, "Yes.", 1)
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group SET sent_to_id = '00000000-0000-0000-0000-000000000021', addressed_to = '{00000000-0000-0000-0000-000000000021}' WHERE id = '00000000-0000-0000-0000-000001609001';
UPDATE chat_message_group SET visibility = 'side', addressed_to = '{00000000-0000-0000-0000-000000000028}' WHERE id = '00000000-0000-0000-0000-000001609003';
UPDATE chat_message_group SET visibility = 'side', addressed_to = '{00000000-0000-0000-0000-000000000026}' WHERE id = '00000000-0000-0000-0000-000001609004';
UPDATE chat_message_group SET visibility = 'side', addressed_to = '{00000000-0000-0000-0000-000000000021}' WHERE id = '00000000-0000-0000-0000-000001609005';
UPDATE chat_message_group SET visibility = 'side', addressed_to = '{00000000-0000-0000-0000-000000000028}' WHERE id = '00000000-0000-0000-0000-000001609006';`); err != nil {
		t.Fatal(err)
	}
	target, err := queries.ResolveCurrentApplicationTurn(t.Context(), sqlcgen.ResolveCurrentApplicationTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		QuestionID:     mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000001609"),
		ConversationID: pgConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")),
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if target.ParticipantContextHistory != "since_joined" {
		t.Fatalf("participant mode %q", target.ParticipantContextHistory)
	}
	history := json.RawMessage(target.ChatHistoryJson)
	refs, err := agentexecutionapp.DecodeChatHistoryRefs(history, json.RawMessage(target.ChatHistoryRefsJson))
	if err != nil || len(refs) != 6 {
		t.Fatalf("refs: %s %v", target.ChatHistoryRefsJson, err)
	}
	type facts struct{ own, addressed, side, after, answered bool }
	want := []facts{
		{addressed: true, answered: true},
		{own: true, after: true},
		{side: true, after: true},
		{side: true, after: true},
		{addressed: true, side: true, after: true, answered: true},
		{own: true, side: true, after: true},
	}
	for index, expected := range want {
		ref := refs[index]
		if got := (facts{ref.OwnAgent, ref.Addressed, ref.Side, ref.AfterJoined, ref.AnsweredByReader}); got != expected {
			t.Errorf("refs[%d]=%+v, want %+v", index, got, expected)
		}
	}
	texts := func(settings contextview.Settings) string {
		t.Helper()
		view, err := agentexecutionapp.BuildReaderView(settings, history, refs)
		if err != nil {
			t.Fatal(err)
		}
		var groups []postgresHistoryGroup
		if err := json.Unmarshal(view.History, &groups); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(groups))
		for _, group := range groups {
			text, _ := group.Content[0]["text"].(string)
			out = append(out, text)
		}
		return strings.Join(out, "|")
	}
	for _, c := range []struct {
		settings contextview.Settings
		want     string
	}{
		{contextview.Default, "plan the release|Three steps.|is step 2 tests?|Yes."},
		{contextview.Default.WithParticipant(target.ParticipantContextHistory), "Three steps.|is step 2 tests?|Yes."},
		{contextview.Settings{History: contextview.HistoryAddressedOnly, SideTalk: contextview.SideTalkNone}, "plan the release|Three steps."},
	} {
		if got := texts(c.settings); got != c.want {
			t.Errorf("%+v: view %q, want %q", c.settings, got, c.want)
		}
	}
}
