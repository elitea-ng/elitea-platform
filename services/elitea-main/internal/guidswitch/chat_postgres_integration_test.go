package guidswitch_test

// The objects of a chat on a database of the real migrations (ADR-0068
// Amendment 3, issue #4679): messages, items and the other kinds that are not in
// the map are converted through their own table, in every column that refers to
// them, and the order of the messages is the same before and after.

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// chatRows holds a chat of two agents and a person. The messages 4, 5 and 6 have
// the same time, and message 5 answers message 6, so only the number says the order.
const chatRows = `
INSERT INTO p_1.chat_conversation_folders (id, name, owner_id) VALUES (3, 'work', 1);
INSERT INTO p_1.chat_participants (id, uuid, entity_name, entity_meta, meta) VALUES
  (11, gen_random_uuid(), 'user', '{"id": 1}', '{}'), (12, gen_random_uuid(), 'dummy', '{}', '{"name": "one"}'), (13, gen_random_uuid(), 'dummy', '{}', '{"name": "two"}');
INSERT INTO p_2.chat_participants (id, uuid, entity_name, entity_meta, meta) VALUES (12, gen_random_uuid(), 'user', '{"id": 1}', '{}');
INSERT INTO p_1.chat_conversations (id, uuid, name, author_id, folder_id, attachment_participant_id, meta) VALUES
  (21, gen_random_uuid(), 'floor', 1, 3, 13, '{"floor": {"policy": "lead", "lead_participant_id": 12}}'),
  (22, gen_random_uuid(), 'gone lead', 1, NULL, NULL, '{"floor": {"policy": "lead", "lead_participant_id": 98}}');
INSERT INTO p_1.chat_participant_mapping (conversation_id, participant_id) VALUES (21, 11), (21, 12), (21, 13);
INSERT INTO p_1.chat_message_group (id, uuid, conversation_id, author_participant_id, sent_to_id, reply_to_id, created_at, addressed_to, meta) VALUES
  (6, gen_random_uuid(), 21, 11, 12, NULL, '2026-01-01', '{13,12}', '{}'),
  (4, gen_random_uuid(), 21, 11, NULL, NULL, '2026-01-01', '{}', '{}'),
  (5, gen_random_uuid(), 21, 12, NULL, 6, '2026-01-01', '{}', '{}');
UPDATE p_1.chat_message_group SET meta = jsonb_build_object('thread_id', (SELECT uuid::text FROM p_1.chat_conversations WHERE id = 21) || ':12') WHERE id = 5;
INSERT INTO p_1.chat_message_items (id, uuid, item_type, order_index, message_group_id) VALUES
  (32, gen_random_uuid(), 'text_message', 0, 5), (31, gen_random_uuid(), 'canvas_message', 0, 5);
INSERT INTO p_1.chat_messages_text (id, content) VALUES (32, 'text of 32');
INSERT INTO p_1.chat_messages_canvas (id, name, canvas_type) VALUES (31, 'page', 'text');
INSERT INTO p_1.chat_canvas_versions (id, canvas_item_id, canvas_content, code_language, created_at) VALUES (41, 31, 'old', '', '2026-01-01'), (42, 31, 'new', '', '2026-01-01');
INSERT INTO p_1.chat_message_trace_step (id, message_group_id, kind, run_id) VALUES (52, 5, 'tool_call', 'b'), (51, 5, 'tool_call', 'a');
INSERT INTO p_1.chat_message_feedback (id, message_group_uuid, user_id, rating) SELECT 61, uuid, 1, 1 FROM p_1.chat_message_group WHERE id = 5;
INSERT INTO p_1.chat_message_context_view_frames (id, conversation_id, reader_participant_id, base_frame_id, depth, body, entry_count) OVERRIDING SYSTEM VALUE VALUES
  (71, 21, 12, NULL, 0, '[]', 0), (72, 21, 12, 71, 1, '[]', 0);
INSERT INTO p_1.chat_message_context_views (message_group_uuid, reader_participant_id, history, include_side_talk, window_tokens, digest, frame_id)
  SELECT uuid, 12, 'full', 'party', 1, repeat('0', 64), 72 FROM p_1.chat_message_group WHERE id = 5;
INSERT INTO p_1.chat_conversation_reads (conversation_id, user_id, last_read_message_id) VALUES (21, 1, 6), (21, 2, 99);
INSERT INTO elitea_chat.shared_chat_links (id, token_hash, project_id, conversation_id, scope, message_group_ids, created_by) VALUES
  (81, '\x01', 1, 21, 'partial', '{5,99,6}', '1'), (82, '\x02', 1, 21, 'all', '{}', '1');
INSERT INTO p_1.chat_sync_tombstones (kind, entity_id, entity_uuid, group_id) VALUES ('message_group', 2, gen_random_uuid(), 2);
`

func TestTheObjectsOfAChatAreGUIDsAndKeepTheirOrder(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, chatRows)
	guid := func(sql string) string { return scalar[string](t, pool, sql) }
	uuidOf := func(table, id string) string { return guid(`SELECT uuid::text FROM p_1.` + table + ` WHERE id = ` + id) }
	project := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`)
	chat, folder := uuidOf("chat_conversations", "21"), uuidOf("chat_conversation_folders", "3")
	user, one, two := uuidOf("chat_participants", "11"), uuidOf("chat_participants", "12"), uuidOf("chat_participants", "13")
	m4, m5, m6 := uuidOf("chat_message_group", "4"), uuidOf("chat_message_group", "5"), uuidOf("chat_message_group", "6")
	text, canvas := uuidOf("chat_message_items", "32"), uuidOf("chat_message_items", "31")
	version, frame1, frame2 := uuidOf("chat_canvas_versions", "42"), uuidOf("chat_message_context_view_frames", "71"), uuidOf("chat_message_context_view_frames", "72")
	feedback := uuidOf("chat_message_feedback", "61")
	link := guid(`SELECT uuid::text FROM elitea_chat.shared_chat_links WHERE id = 81`)

	options := guidswitch.Options{Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(), MappingTable: true, RunID: "run-chat"}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	s := schemaOf(t, project)
	q := func(sql string) string { return strings.ReplaceAll(sql, "$S", s) }
	col := func(sql string) []string { return column(t, pool, q(sql)) }

	// The same order as the numbers had, also for the same time.
	require.Equal(t, []string{m4, m5, m6}, col(`SELECT id::text FROM $S.chat_message_group WHERE conversation_id = '`+chat+`' ORDER BY created_at, seq`))
	require.Equal(t, []string{canvas, text}, col(`SELECT id::text FROM $S.chat_message_items ORDER BY order_index, seq`))
	require.Equal(t, version, guid(q(`SELECT id::text FROM $S.chat_canvas_versions ORDER BY created_at DESC, seq DESC LIMIT 1`)))
	require.Equal(t, []string{"a", "b"}, col(`SELECT run_id FROM $S.chat_message_trace_step ORDER BY seq`))
	exec(t, pool, q(`INSERT INTO $S.chat_message_group (conversation_id, author_participant_id, created_at) VALUES ('`+chat+`', '`+user+`', '2026-01-01')`))
	require.Equal(t, "7", guid(q(`SELECT max(seq)::text FROM $S.chat_message_group`)), "a new message comes after every old one")

	// What refers to a message, an item, a frame or a participant.
	require.Equal(t, m6+"|"+one, guid(q(`SELECT reply_to_id::text || '|' || author_participant_id::text FROM $S.chat_message_group WHERE id = '`+m5+`'`)))
	require.Equal(t, []string{two, one}, col(`SELECT unnest(addressed_to)::text FROM $S.chat_message_group WHERE id = '`+m6+`'`))
	require.Equal(t, chat+":"+one, guid(q(`SELECT meta->>'thread_id' FROM $S.chat_message_group WHERE id = '`+m5+`'`)))
	require.Equal(t, []string{m5, m5}, col(`SELECT message_group_id::text FROM $S.chat_message_items`))
	require.Equal(t, []string{m5, m5}, col(`SELECT message_group_id::text FROM $S.chat_message_trace_step`))
	require.Equal(t, text, guid(q(`SELECT id::text FROM $S.chat_messages_text WHERE content = 'text of 32'`)))
	require.Equal(t, canvas, guid(q(`SELECT DISTINCT canvas_item_id::text FROM $S.chat_canvas_versions`)))
	require.Equal(t, feedback+"|"+m5, guid(q(`SELECT id::text || '|' || message_group_uuid::text FROM $S.chat_message_feedback`)))
	require.Equal(t, frame2+"|"+frame1, guid(q(`SELECT id::text || '|' || base_frame_id::text FROM $S.chat_message_context_view_frames WHERE base_frame_id IS NOT NULL`)))
	require.Equal(t, frame2+"|"+one, guid(q(`SELECT frame_id::text || '|' || reader_participant_id::text FROM $S.chat_message_context_views`)))
	require.ElementsMatch(t, []string{m6, "null"}, col(`SELECT COALESCE(last_read_message_id::text, 'null') FROM $S.chat_conversation_reads`))
	require.Equal(t, folder+"|"+two+"|"+one, guid(q(`SELECT folder_id::text || '|' || attachment_participant_id::text || '|' || (meta #>> '{floor,lead_participant_id}') FROM $S.chat_conversations WHERE id = '`+chat+`'`)))
	require.Equal(t, []string{m5, m6}, col(`SELECT unnest(message_group_ids)::text FROM elitea_chat.shared_chat_links WHERE id = '`+link+`'`), "a message that is gone leaves the list, the order stays")
	require.Zero(t, scalar[int](t, pool, q(`SELECT count(*) FROM $S.chat_sync_tombstones WHERE kind = 'message_group'`)))

	// Messages and items are not in the table of old numbers; participants and folders are.
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind IN ('message_group', 'message_item', 'canvas_item', 'canvas_version', 'trace_step', 'context_frame')`))
	require.Equal(t, one, guid(`SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'participant' AND old_project_number = 1 AND old_number = 12`))
	require.Equal(t, folder, guid(`SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'chat_folder' AND old_number = 3`))

	// The keys to the old uuid column came back as keys to id: a deleted message takes its rows with it.
	exec(t, pool, q(`DELETE FROM $S.chat_message_group WHERE id = '`+m5+`'`))
	for _, table := range []string{"chat_message_feedback", "chat_message_context_views", "chat_message_trace_step"} {
		require.Zero(t, scalar[int](t, pool, q(`SELECT count(*) FROM $S.`+table)), table)
	}
	require.Equal(t, m5, guid(q(`SELECT entity_id::text FROM $S.chat_sync_tombstones WHERE kind = 'message_group'`)))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'elitea_switch'`))
}
