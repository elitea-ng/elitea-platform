package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresCurrentApplicationTurnAllowsASecondMessageOnTheSameConversation(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID, _ := currentPGUUID("10000000-0000-4000-8000-000000000031")
	resolve := sqlcgen.ResolveCurrentApplicationTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		QuestionID: mustCurrentPGUUID(
			t,
			"20000000-0000-4000-8000-000000000031",
		),
		ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
	}
	firstTarget, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if firstTarget.ApplicationID != objectids.PG(objectids.ApplicationIDFromTestNumber(31)) || firstTarget.ApplicationVersionID != objectids.PG(objectids.ApplicationVersionIDFromTestNumber(41)) {
		t.Fatalf("first target=%+v", firstTarget)
	}
	var versionDetails struct {
		Skills []struct {
			SkillID        string         `json:"skill_id"`
			SkillVersionID string         `json:"skill_version_id"`
			Name           string         `json:"name"`
			VersionName    string         `json:"version_name"`
			Description    string         `json:"description"`
			IconMeta       map[string]any `json:"icon_meta"`
			Instructions   string         `json:"instructions"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(
		[]byte(firstTarget.ApplicationVersionDetailsJson),
		&versionDetails,
	); err != nil {
		t.Fatalf("decode application version details: %v", err)
	}
	if len(versionDetails.Skills) != 1 ||
		versionDetails.Skills[0].SkillID != objectids.SkillIDFromTestNumber(61).String() ||
		versionDetails.Skills[0].SkillVersionID != objectids.SkillVersionIDFromTestNumber(71).String() ||
		versionDetails.Skills[0].Name != "release-proof" ||
		versionDetails.Skills[0].VersionName != "base" ||
		versionDetails.Skills[0].Description != "Release proof skill" ||
		versionDetails.Skills[0].Instructions != "Return RELEASE-PROOF" ||
		versionDetails.Skills[0].IconMeta["icon"] != "proof" {
		t.Fatalf("application skills=%s", firstTarget.ApplicationVersionDetailsJson)
	}
	if firstTarget.ChatHistoryJson != "[]" {
		t.Fatalf("first chat history=%s", firstTarget.ChatHistoryJson)
	}

	firstResponse := insertPostgresCurrentApplicationTurn(
		t,
		queries,
		conversationID,
		"20000000-0000-4000-8000-000000000031",
		"30000000-0000-4000-8000-000000000031",
		"40000000-0000-4000-8000-000000000031",
		"first turn",
		"execution-agent-turn-1",
	)
	completePostgresCurrentApplicationTurn(
		t,
		tx,
		firstResponse,
		"first response",
	)
	resolve.QuestionID = mustCurrentPGUUID(
		t,
		"50000000-0000-4000-8000-000000000031",
	)
	secondTarget, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve)
	if err != nil {
		t.Fatalf("resolve after first persisted turn: %v", err)
	}
	if secondTarget.ApplicationID != firstTarget.ApplicationID ||
		secondTarget.ApplicationVersionID != firstTarget.ApplicationVersionID {
		t.Fatalf("target changed across turns: first=%+v second=%+v", firstTarget, secondTarget)
	}
	var history []struct {
		Role             string              `json:"role"`
		Content          []map[string]string `json:"content"`
		AdditionalKwargs map[string]any      `json:"additional_kwargs"`
	}
	if err := json.Unmarshal([]byte(secondTarget.ChatHistoryJson), &history); err != nil {
		t.Fatalf("decode second chat history: %v", err)
	}
	if len(history) != 2 || history[0].Role != "user" ||
		len(history[0].Content) != 1 || history[0].Content[0]["text"] != "first turn" ||
		history[1].Role != "assistant" || len(history[1].Content) != 1 ||
		history[1].Content[0]["text"] != "first response" {
		t.Fatalf("second chat history=%s", secondTarget.ChatHistoryJson)
	}
	secondResponse := insertPostgresCurrentApplicationTurn(
		t,
		queries,
		conversationID,
		"50000000-0000-4000-8000-000000000031",
		"60000000-0000-4000-8000-000000000031",
		"70000000-0000-4000-8000-000000000031",
		"second turn",
		"execution-agent-turn-2",
	)
	if firstResponse == secondResponse {
		t.Fatal("distinct turns reused one response message identity")
	}
	thirdQuestionID := mustCurrentPGUUID(
		t,
		"80000000-0000-4000-8000-000000000031",
	)
	thirdQuestionItemID := mustCurrentPGUUID(
		t,
		"90000000-0000-4000-8000-000000000031",
	)
	thirdResponseID := mustCurrentPGUUID(
		t,
		"a0000000-0000-4000-8000-000000000031",
	)
	resolve.QuestionID = thirdQuestionID
	if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("overlapping turn resolution error=%v", err)
	}
	_, err = queries.InsertCurrentApplicationTurn(
		t.Context(),
		sqlcgen.InsertCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationID: objectids.ApplicationIDFromTestNumber(31),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: thirdQuestionID, QuestionMeta: []byte(`{}`),
			QuestionItemID: thirdQuestionItemID, UserInput: "overlap",
			ResponseMessageID:   thirdResponseID,
			ExecutionGeneration: "80000000-0000-4000-8000-000000000031",
			ExecutionID:         "execution-agent-overlap",
		},
	)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("overlapping turn error=%v", err)
	}

	var groups, questions, responses int
	var contents []string
	if err := tx.QueryRow(t.Context(), `
SELECT count(*),
       count(*) FILTER (WHERE sent_to_id = '00000000-0000-0000-0000-000000000021'),
       count(*) FILTER (WHERE reply_to_id IS NOT NULL),
       array_agg(text.content ORDER BY message_group.seq)
           FILTER (WHERE text.content IS NOT NULL)
FROM chat_message_group AS message_group
LEFT JOIN chat_message_items AS item
  ON item.message_group_id = message_group.id
LEFT JOIN chat_messages_text AS text
  ON text.id = item.id`).Scan(&groups, &questions, &responses, &contents); err != nil {
		t.Fatal(err)
	}
	if groups != 4 || questions != 2 || responses != 2 ||
		len(contents) != 3 || contents[0] != "first turn" ||
		contents[1] != "first response" || contents[2] != "second turn" {
		t.Fatalf(
			"groups=%d questions=%d responses=%d contents=%v",
			groups,
			questions,
			responses,
			contents,
		)
	}

	completePostgresCurrentApplicationTurn(
		t,
		tx,
		secondResponse,
		"second response",
	)
	markPostgresResponseAsSupersededOrphan(t, tx, firstResponse)
	if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); err != nil {
		t.Fatalf("resolve with superseded orphan response: %v", err)
	}
	if _, err := queries.InsertCurrentApplicationTurn(
		t.Context(),
		sqlcgen.InsertCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationID: objectids.ApplicationIDFromTestNumber(31),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: thirdQuestionID, QuestionMeta: []byte(`{}`),
			QuestionItemID: thirdQuestionItemID, UserInput: "after orphan",
			ResponseMessageID:   thirdResponseID,
			ExecutionGeneration: "80000000-0000-4000-8000-000000000031",
			ExecutionID:         "execution-agent-after-orphan",
		},
	); err != nil {
		t.Fatalf("insert with superseded orphan response: %v", err)
	}
}

// conversationToolkitRestore removes the toolkit participant 25 a case added.
const conversationToolkitRestore = `WITH removed AS (
    DELETE FROM chat_participant_mapping WHERE conversation_id = '10000000-0000-4000-8000-000000000031' AND participant_id = '00000000-0000-0000-0000-000000000025'
)
DELETE FROM chat_participants WHERE id = '00000000-0000-0000-0000-000000000025'`

func TestPostgresCurrentApplicationTurnAdmitsSupportedFeaturesAndRejectsUnsupportedOnes(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	resolve := sqlcgen.ResolveCurrentApplicationTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		QuestionID:     mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000039"),
		ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
	}
	insert := sqlcgen.InsertCurrentApplicationTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationID: objectids.ApplicationIDFromTestNumber(31),
		ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		QuestionID: resolve.QuestionID, QuestionMeta: []byte(`{}`),
		QuestionItemID:      mustCurrentPGUUID(t, "30000000-0000-4000-8000-000000000039"),
		UserInput:           "must fall back",
		ResponseMessageID:   mustCurrentPGUUID(t, "40000000-0000-4000-8000-000000000039"),
		ExecutionGeneration: "50000000-0000-4000-8000-000000000039",
		ExecutionID:         "execution-agent-unsupported",
	}
	if _, err := tx.Exec(t.Context(), "SAVEPOINT default_internal_mcp"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE chat_conversations
SET meta = jsonb_set(meta, '{internal_tools}', '["internal_mcp"]'::jsonb)
WHERE id = '10000000-0000-4000-8000-000000000031'`); err != nil {
		t.Fatal(err)
	}
	if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); err != nil {
		t.Fatalf("resolve selected application with default internal_mcp: %v", err)
	}
	if _, err := queries.InsertCurrentApplicationTurn(t.Context(), insert); err != nil {
		t.Fatalf("insert selected application turn with default internal_mcp: %v", err)
	}
	if _, err := tx.Exec(t.Context(), "ROLLBACK TO SAVEPOINT default_internal_mcp"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "RELEASE SAVEPOINT default_internal_mcp"); err != nil {
		t.Fatal(err)
	}

	// #946: an ENABLED, non-empty project_context row is ADMITTED. It used to
	// be a refusal case in the table below — the resolver carried a
	// NOT EXISTS (… type = 'project_context' …) clause, so the moment Settings >
	// Project Context (or the project_context_builder module) wrote a context,
	// every send in that project answered 422 unsupported_agent_execution, the
	// send that would have turned the context back off included. The gate is
	// gone and the content is INJECTED instead
	// (internal/application/agentexecution/projectcontext.go), so this fixture
	// now pins the opposite property: the row must not cost the project its chat.
	if _, err := tx.Exec(t.Context(), "SAVEPOINT enabled_project_context"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO configuration (
    id, uuid, project_id, elitea_title, type, section, data, meta,
    shared, status_ok, source, author_id
, created_at) VALUES (
    2, '60000000-0000-4000-8000-000000000039', '00000000-0000-0000-0000-000000000001', 'project_context_gate',
    'project_context', 'project',
    '{"content":"Project instructions","enabled":true}'::jsonb,
    '{}'::jsonb, false, true, 'user', '00000000-0000-0000-0000-000000000011'
, now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); err != nil {
		t.Fatalf("resolve selected application with an enabled project context: %v", err)
	}
	if _, err := queries.InsertCurrentApplicationTurn(t.Context(), insert); err != nil {
		t.Fatalf("insert selected application turn with an enabled project context: %v", err)
	}
	if _, err := tx.Exec(t.Context(), "ROLLBACK TO SAVEPOINT enabled_project_context"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "RELEASE SAVEPOINT enabled_project_context"); err != nil {
		t.Fatal(err)
	}

	// #3535: a conversation TOOLKIT participant is admitted on both
	// statements (it used to refuse every agent turn), and the resolver
	// carries it as a participant tool, once (the repository then dedupes
	// it against the version's own tools, withParticipantToolkits).
	if _, err := tx.Exec(t.Context(), "SAVEPOINT conversation_toolkit"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `WITH toolkit AS (
    INSERT INTO chat_participants (id, entity_name, entity_meta)
    VALUES (
        '00000000-0000-0000-0000-000000000025', 'toolkit',
        '{"id":"00000000-0000-0000-0000-000000000051","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb
    )
    RETURNING id
)
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT '10000000-0000-4000-8000-000000000031'::uuid, toolkit.id, '{}'::jsonb, now() AT TIME ZONE 'UTC' FROM toolkit`); err != nil {
		t.Fatal(err)
	}
	toolkitRow, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve)
	if err != nil {
		t.Fatalf("resolve selected application with a conversation toolkit: %v", err)
	}
	var participantTools []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(toolkitRow.ParticipantToolsJson), &participantTools); err != nil ||
		len(participantTools) != 1 || participantTools[0].ID != objectids.ToolkitIDFromTestNumber(51).String() || participantTools[0].Type != "aha" {
		t.Fatalf("participant tools = %s (%v), want toolkit 51 once", toolkitRow.ParticipantToolsJson, err)
	}
	if _, err := queries.InsertCurrentApplicationTurn(t.Context(), insert); err != nil {
		t.Fatalf("insert selected application turn with a conversation toolkit: %v", err)
	}
	if _, err := tx.Exec(t.Context(), "ROLLBACK TO SAVEPOINT conversation_toolkit"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "RELEASE SAVEPOINT conversation_toolkit"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		apply   string
		restore string
	}{
		{
			name: "application internal tools",
			// The catalogue names (attachments, planner, ...) are ADMITTED
			// since the gates widened to the authorable set; what the version
			// gate still refuses is a name outside the catalogue. The same
			// synthetic name is the Rust corpus's refusal fixture.
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', '["not_a_platform_tool"]'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
		{
			// The non-array shape, held against the SELECTED application's own
			// gate rather than the adhoc negative branch. It must classify
			// (pgx.ErrNoRows -> 422), never raise 22023 -> 500. The clause it
			// exercises already wraps `jsonb_array_elements` in the CASE; this
			// pins that it keeps doing so.
			name: "application internal tools scalar",
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', '"planner"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
		{
			// #3535: a toolkit participant is admitted (above), also when its
			// toolkit was deleted (#4081); one of another project still
			// refuses (toolkit_invalid).
			name: "conversation toolkit of another project",
			apply: `WITH toolkit AS (
    INSERT INTO chat_participants (id, entity_name, entity_meta)
    VALUES (
        '00000000-0000-0000-0000-000000000025', 'toolkit',
        '{"id":"00000000-0000-0000-0000-000000000999","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb
    )
    RETURNING id
)
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
SELECT '10000000-0000-4000-8000-000000000031'::uuid, toolkit.id, '{}'::jsonb, now() AT TIME ZONE 'UTC' FROM toolkit`,
			restore: conversationToolkitRestore,
		},
		{
			name: "summarized history",
			apply: `UPDATE chat_conversations
SET meta = jsonb_set(
    meta,
    '{context_analytics}',
    '{"last_summarization":{"summary_content":"Earlier context"}}'::jsonb
)
WHERE id = '10000000-0000-4000-8000-000000000031'`,
			restore: `UPDATE chat_conversations SET meta = meta - 'context_analytics' WHERE id = '10000000-0000-4000-8000-000000000031'`,
		},
		{
			name: "context message history",
			apply: `WITH message_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, sent_to_id, meta, is_streaming
    , created_at) VALUES (
        '80000000-0000-4000-8000-000000000039', '00000000-0000-0000-0000-000000000020', '10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000021', '{}'::jsonb, false
    , now() AT TIME ZONE 'UTC')
    RETURNING id
), message_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id
    , created_at)
    SELECT '90000000-0000-4000-8000-000000000039',
           'context_message', 0, '{}'::jsonb, message_group.id, now() AT TIME ZONE 'UTC'
    FROM message_group
    RETURNING id
)
INSERT INTO chat_messages_context (id, context_data, context_type)
SELECT message_item.id, '{"user_id":"00000000-0000-0000-0000-000000000011","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb,
       'support_assistant_context'
FROM message_item`,
			restore: `WITH removed_context AS (
    DELETE FROM chat_messages_context
    WHERE id = (
        SELECT id FROM chat_message_items
        WHERE id = '90000000-0000-4000-8000-000000000039'
    )
), removed_item AS (
    DELETE FROM chat_message_items
    WHERE id = '90000000-0000-4000-8000-000000000039'
)
DELETE FROM chat_message_group
WHERE id = '80000000-0000-4000-8000-000000000039'`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := tx.Exec(t.Context(), test.apply); err != nil {
				t.Fatal(err)
			}
			if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("resolve error=%v", err)
			}
			if _, err := queries.InsertCurrentApplicationTurn(t.Context(), insert); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("insert error=%v", err)
			}
			if _, err := tx.Exec(t.Context(), test.restore); err != nil {
				t.Fatal(err)
			}
		})
	}

	if _, err := queries.ResolveCurrentApplicationTurn(t.Context(), resolve); err != nil {
		t.Fatalf("bounded application turn remained rejected after restoring fixtures: %v", err)
	}
}

func TestPostgresCurrentPipelineTurnAdmitsDirectAndAdhocEntryModes(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
UPDATE application_versions
SET agent_type = 'pipeline',
    instructions = 'nodes:\n  - id: draft\n    type: llm\n  - id: approve\n    type: hitl\nedges:\n  - from: draft\n    to: approve'
WHERE id = '00000000-0000-0000-0000-000000000041';
UPDATE chat_participants
SET meta = jsonb_set(meta::jsonb, '{agent_type}', '"pipeline"'::jsonb)::json
WHERE id = '00000000-0000-0000-0000-000000000030'`); err != nil {
		t.Fatal(err)
	}

	queries := sqlcgen.New(tx)
	directConversation := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	directQuestion := mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000037")
	direct, err := queries.ResolveCurrentApplicationTurn(
		t.Context(),
		sqlcgen.ResolveCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)), QuestionID: directQuestion,
			ConversationID: objectids.ConversationID(directConversation.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		},
	)
	if err != nil {
		t.Fatalf("resolve direct pipeline: %v", err)
	}
	var versionDetails map[string]any
	if err := json.Unmarshal([]byte(direct.ApplicationVersionDetailsJson), &versionDetails); err != nil ||
		versionDetails["agent_type"] != "pipeline" ||
		versionDetails["instructions"] == "" {
		t.Fatalf("direct pipeline version=%s error=%v", direct.ApplicationVersionDetailsJson, err)
	}
	if _, err := queries.InsertCurrentApplicationTurn(
		t.Context(),
		sqlcgen.InsertCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationID: objectids.ApplicationIDFromTestNumber(31),
			ConversationID: objectids.ConversationID(directConversation.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: directQuestion, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "30000000-0000-4000-8000-000000000037"),
			UserInput:           "run direct pipeline",
			ResponseMessageID:   mustCurrentPGUUID(t, "40000000-0000-4000-8000-000000000037"),
			ExecutionGeneration: "20000000-0000-4000-8000-000000000037",
			ExecutionID:         "execution-pipeline-direct",
		},
	); err != nil {
		t.Fatalf("insert direct pipeline turn: %v", err)
	}

	adhocConversation := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")
	adhocQuestion := mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000000037")
	adhoc, err := queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: adhocQuestion, ConversationID: objectids.ConversationID(adhocConversation.Bytes),
		},
	)
	if err != nil {
		t.Fatalf("resolve ad-hoc pipeline: %v", err)
	}
	var tools []map[string]any
	if err := json.Unmarshal([]byte(adhoc.ToolsJson), &tools); err != nil || len(tools) != 2 ||
		tools[1]["type"] != "application" || tools[1]["agent_type"] != "pipeline" {
		t.Fatalf("ad-hoc pipeline tools=%s error=%v", adhoc.ToolsJson, err)
	}
	if _, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(adhocConversation.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: adhocQuestion, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "60000000-0000-4000-8000-000000000037"),
			UserInput:           "run attached pipeline",
			ResponseMessageID:   mustCurrentPGUUID(t, "70000000-0000-4000-8000-000000000037"),
			ExecutionGeneration: "50000000-0000-4000-8000-000000000037",
			ExecutionID:         "execution-pipeline-adhoc",
		},
	); err != nil {
		t.Fatalf("insert ad-hoc pipeline turn: %v", err)
	}
}

func TestPostgresCurrentNestedApplicationTurnPreservesThreeTierContract(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
INSERT INTO applications (id, name, owner_id, created_at, updated_at) VALUES
    ('00000000-0000-0000-0000-000000000032', 'nested-orchestrator', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('00000000-0000-0000-0000-000000000033', 'nested-leaf', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('00000000-0000-0000-0000-000000000034', 'attached-orchestrator', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('00000000-0000-0000-0000-000000000035', 'attached-leaf', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');
INSERT INTO application_versions (
    id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings
, created_at) VALUES
    ('00000000-0000-0000-0000-000000000042', '00000000-0000-0000-0000-000000000032', 'nested-orchestrator', 'draft', '00000000-0000-0000-0000-000000000011',
     '{"model_name":"test"}'::jsonb, 'Delegate once', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000043', '00000000-0000-0000-0000-000000000033', 'nested-leaf', 'draft', '00000000-0000-0000-0000-000000000011',
     '{"model_name":"test"}'::jsonb, 'Return the result', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000044', '00000000-0000-0000-0000-000000000034', 'attached-orchestrator', 'draft', '00000000-0000-0000-0000-000000000011',
     '{"model_name":"test"}'::jsonb, 'Delegate once', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000045', '00000000-0000-0000-0000-000000000035', 'attached-leaf', 'draft', '00000000-0000-0000-0000-000000000011',
     '{"model_name":"test"}'::jsonb, 'Return the result', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at) VALUES
    ('00000000-0000-0000-0000-000000000052', 'application', 'nested-orchestrator', NULL,
     '{"application_id":"00000000-0000-0000-0000-000000000032","application_version_id":"00000000-0000-0000-0000-000000000042"}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000053', 'application', 'nested-leaf', NULL,
     '{"application_id":"00000000-0000-0000-0000-000000000033","application_version_id":"00000000-0000-0000-0000-000000000043"}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000054', 'application', 'attached-leaf', NULL,
     '{"application_id":"00000000-0000-0000-0000-000000000035","application_version_id":"00000000-0000-0000-0000-000000000045"}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, now() AT TIME ZONE 'UTC');
INSERT INTO entity_tool_mapping (
    tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at
) VALUES
    ('00000000-0000-0000-0000-000000000052', '00000000-0000-0000-0000-000000000031', '00000000-0000-0000-0000-000000000041', 'agent', NULL, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000053', '00000000-0000-0000-0000-000000000032', '00000000-0000-0000-0000-000000000042', 'agent', NULL, now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000054', '00000000-0000-0000-0000-000000000034', '00000000-0000-0000-0000-000000000044', 'agent', NULL, now() AT TIME ZONE 'UTC');
UPDATE chat_participants
SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000034","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb,
    meta = '{"name":"attached-orchestrator","description":"Nested child","agent_type":"agent"}'::json
WHERE id = '00000000-0000-0000-0000-000000000030';
UPDATE chat_participant_mapping
SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000044","variables":[],"agent_type":"agent"}'::jsonb
WHERE conversation_id = '10000000-0000-4000-8000-000000000032' AND participant_id = '00000000-0000-0000-0000-000000000030';`); err != nil {
		t.Fatal(err)
	}

	queries := sqlcgen.New(tx)
	if err := validateCurrentApplicationNesting(t.Context(), queries, objectids.ApplicationVersionIDFromTestNumber(41), 1); err != nil {
		t.Fatalf("validate selected three-tier agent: %v", err)
	}
	direct, err := queries.ResolveCurrentApplicationTurn(
		t.Context(),
		sqlcgen.ResolveCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			QuestionID:     mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000038"),
			ConversationID: objectids.ConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031").Bytes),
			ProjectID:      objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	var versionDetails struct {
		Tools []struct {
			Type      string         `json:"type"`
			AgentType string         `json:"agent_type"`
			Settings  map[string]any `json:"settings"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(direct.ApplicationVersionDetailsJson), &versionDetails); err != nil ||
		len(versionDetails.Tools) != 1 || versionDetails.Tools[0].Type != "application" ||
		versionDetails.Tools[0].AgentType != "agent" ||
		versionDetails.Tools[0].Settings["application_version_id"] != objectids.ApplicationVersionIDFromTestNumber(42).String() {
		t.Fatalf("direct nested version=%s error=%v", direct.ApplicationVersionDetailsJson, err)
	}

	adhocConversation := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")
	adhocQuestion := mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000000038")
	adhoc, err := queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: adhocQuestion, ConversationID: objectids.ConversationID(adhocConversation.Bytes),
		},
	)
	if err != nil {
		t.Fatalf("resolve attached nested agent: %v", err)
	}
	filtered, err := filterCurrentAdhocApplicationNesting(
		t.Context(),
		queries,
		NewCompositionSource(tx, schema(objectids.ProjectIDFromTestNumber(1).String())),
		json.RawMessage(adhoc.ToolsJson),
	)
	if err != nil {
		t.Fatal(err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(filtered, &tools); err != nil || len(tools) != 2 ||
		tools[1]["type"] != "application" || tools[1]["agent_type"] != "agent" {
		t.Fatalf("ad-hoc nested tools=%s error=%v", filtered, err)
	}
	if _, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(adhocConversation.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: adhocQuestion, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "60000000-0000-4000-8000-000000000038"),
			UserInput:           "run attached nested agent",
			ResponseMessageID:   mustCurrentPGUUID(t, "70000000-0000-4000-8000-000000000038"),
			ExecutionGeneration: "50000000-0000-4000-8000-000000000038",
			ExecutionID:         "execution-nested-adhoc",
		},
	); err != nil {
		t.Fatalf("insert attached nested turn: %v", err)
	}
}

func TestPostgresCurrentAdhocTurnPreservesToolsHistoryAndOverlapGate(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")
	resolve := sqlcgen.ResolveCurrentAdhocTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		QuestionID:     mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000032"),
		ConversationID: objectids.ConversationID(conversationID.Bytes),
	}
	first, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if first.TargetParticipantID != objectids.ParticipantIDFromTestNumber(23) || first.Instructions != "Conversation instructions\n\nUser defaults" ||
		first.LlmSettingsJson != `{"max_tokens": 1024, "model_name": "saved", "model_project_id": "00000000-0000-0000-0000-000000000001"}` ||
		first.ChatHistoryJson != "[]" {
		t.Fatalf("first target=%+v", first)
	}
	var tools []map[string]any
	if err := json.Unmarshal([]byte(first.ToolsJson), &tools); err != nil || len(tools) != 2 ||
		tools[0]["id"] != objectids.ToolkitIDFromTestNumber(51).String() || tools[0]["project_id"] != objectids.ProjectIDFromTestNumber(1).String() ||
		tools[0]["type"] != "aha" || tools[1]["type"] != "application" ||
		tools[1]["id"] != nil || tools[1]["name"] != "leaf-agent" ||
		tools[1]["toolkit_name"] != "leaf-agent" || tools[1]["participant_id"] != objectids.ParticipantIDFromTestNumber(30).String() ||
		tools[1]["project_id"] != objectids.ProjectIDFromTestNumber(1).String() ||
		tools[1]["settings"].(map[string]any)["application_id"] != objectids.ApplicationIDFromTestNumber(31).String() ||
		tools[1]["settings"].(map[string]any)["application_version_id"] != objectids.ApplicationVersionIDFromTestNumber(41).String() {
		t.Fatalf("tools=%s error=%v", first.ToolsJson, err)
	}

	firstResponse := insertPostgresCurrentAdhocTurn(
		t, queries, conversationID,
		"20000000-0000-4000-8000-000000000032",
		"30000000-0000-4000-8000-000000000032",
		"40000000-0000-4000-8000-000000000032",
		"first ad-hoc turn", "execution-adhoc-turn-1",
	)
	completePostgresCurrentApplicationTurn(t, tx, firstResponse, "first ad-hoc response")
	insertPostgresSupportContext(
		t,
		tx,
		"20000000-0000-4000-8000-000000000032",
		objectids.UserIDFromTestNumber(11),
		objectids.ProjectIDFromTestNumber(1).String(),
	)
	resolve.QuestionID = mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000000032")
	second, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	var history []map[string]any
	if err := json.Unmarshal([]byte(second.ChatHistoryJson), &history); err != nil || len(history) != 2 {
		t.Fatalf("history=%s error=%v", second.ChatHistoryJson, err)
	}
	secondResponse := insertPostgresCurrentAdhocTurn(
		t, queries, conversationID,
		"50000000-0000-4000-8000-000000000032",
		"60000000-0000-4000-8000-000000000032",
		"70000000-0000-4000-8000-000000000032",
		"second ad-hoc turn", "execution-adhoc-turn-2",
	)
	if firstResponse == secondResponse {
		t.Fatal("distinct ad-hoc turns reused one response message identity")
	}
	resolve.QuestionID = mustCurrentPGUUID(t, "80000000-0000-4000-8000-000000000032")
	if _, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("overlapping ad-hoc resolution error=%v", err)
	}
	_, err = queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID:          mustCurrentPGUUID(t, "80000000-0000-4000-8000-000000000032"),
			QuestionMeta:        []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "90000000-0000-4000-8000-000000000032"),
			UserInput:           "overlap",
			ResponseMessageID:   mustCurrentPGUUID(t, "a0000000-0000-4000-8000-000000000032"),
			ExecutionGeneration: "80000000-0000-4000-8000-000000000032",
			ExecutionID:         "execution-adhoc-overlap",
		},
	)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("overlapping ad-hoc turn error=%v", err)
	}

	completePostgresCurrentApplicationTurn(
		t,
		tx,
		secondResponse,
		"second ad-hoc response",
	)
	markPostgresResponseAsSupersededOrphan(t, tx, firstResponse)
	if _, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve); err != nil {
		t.Fatalf("resolve ad-hoc turn with superseded orphan response: %v", err)
	}
	if _, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: resolve.QuestionID, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "90000000-0000-4000-8000-000000000032"),
			UserInput:           "after orphan",
			ResponseMessageID:   mustCurrentPGUUID(t, "a0000000-0000-4000-8000-000000000032"),
			ExecutionGeneration: "80000000-0000-4000-8000-000000000032",
			ExecutionID:         "execution-adhoc-after-orphan",
		},
	); err != nil {
		t.Fatalf("insert ad-hoc turn with superseded orphan response: %v", err)
	}
}

func TestPostgresCurrentAdhocTurnAdmitsSameProjectMCPToolkit(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
INSERT INTO elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at) VALUES (
    '00000000-0000-0000-0000-000000000052', 'mcp', 'documentation-mcp', 'Saved external MCP server',
    '{"url":"https://mcp.example.invalid/events","selected_tools":["search_docs"]}'::jsonb, '00000000-0000-0000-0000-000000000001',
    '00000000-0000-0000-0000-000000000011', '{"mcp":true}'::jsonb
, now() AT TIME ZONE 'UTC');
INSERT INTO chat_participants (id, entity_name, entity_meta, meta)
VALUES (
    '00000000-0000-0000-0000-000000000025', 'toolkit',
    '{"id":"00000000-0000-0000-0000-000000000052","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, '{"name":"documentation-mcp","mcp":true}'::json
);
INSERT INTO chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
VALUES ('10000000-0000-4000-8000-000000000032', '00000000-0000-0000-0000-000000000025', '{}'::jsonb, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}

	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")
	questionID := mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000039")
	resolved, err := queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: questionID, ConversationID: objectids.ConversationID(conversationID.Bytes),
		},
	)
	if err != nil {
		t.Fatalf("resolve direct MCP toolkit: %v", err)
	}
	var tools []map[string]any
	if err := json.Unmarshal([]byte(resolved.ToolsJson), &tools); err != nil {
		t.Fatalf("decode direct MCP toolkit: %v", err)
	}
	var mcpTool map[string]any
	for _, tool := range tools {
		if tool["id"] == objectids.ToolkitIDFromTestNumber(52).String() {
			mcpTool = tool
			break
		}
	}
	meta, validMeta := mcpTool["meta"].(map[string]any)
	if len(tools) != 3 || mcpTool["type"] != "mcp" ||
		mcpTool["toolkit_name"] != "documentation-mcp" || mcpTool["project_id"] != objectids.ProjectIDFromTestNumber(1).String() ||
		!validMeta || meta["mcp"] != true {
		t.Fatalf("direct MCP tools=%s", resolved.ToolsJson)
	}
	settings, ok := mcpTool["settings"].(map[string]any)
	if !ok || settings["url"] != "https://mcp.example.invalid/events" ||
		!reflect.DeepEqual(settings["selected_tools"], []any{"search_docs"}) {
		t.Fatalf("direct MCP settings=%#v", mcpTool["settings"])
	}

	if _, err := tx.Exec(t.Context(), `
UPDATE chat_participants
SET entity_meta = jsonb_set(entity_meta, '{project_id}', '"00000000-0000-0000-0000-000000000002"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000025'`); err != nil {
		t.Fatal(err)
	}
	_, err = queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID:     mustCurrentPGUUID(t, "50000000-0000-4000-8000-000000000039"),
			ConversationID: objectids.ConversationID(conversationID.Bytes),
		},
	)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-project MCP resolve error=%v", err)
	}
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_participants
SET entity_meta = jsonb_set(entity_meta, '{project_id}', '"00000000-0000-0000-0000-000000000001"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000025'`); err != nil {
		t.Fatal(err)
	}

	if _, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: questionID, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "30000000-0000-4000-8000-000000000039"),
			UserInput:           "use the saved MCP toolkit",
			ResponseMessageID:   mustCurrentPGUUID(t, "40000000-0000-4000-8000-000000000039"),
			ExecutionGeneration: "20000000-0000-4000-8000-000000000039",
			ExecutionID:         "execution-adhoc-mcp",
		},
	); err != nil {
		t.Fatalf("insert direct MCP turn: %v", err)
	}
}

func TestPostgresCurrentAdhocTurnAdmitsApplicationWithMCPChild(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
INSERT INTO elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at) VALUES (
    '00000000-0000-0000-0000-000000000052', 'mcp', 'child-mcp', 'MCP child owned by the attached application',
    '{"url":"https://mcp.example.invalid/events","selected_tools":["search_docs"]}'::jsonb, '00000000-0000-0000-0000-000000000001',
    '00000000-0000-0000-0000-000000000011', '{"mcp":true}'::jsonb
, now() AT TIME ZONE 'UTC');
INSERT INTO entity_tool_mapping (
    tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at
) VALUES ('00000000-0000-0000-0000-000000000052', '00000000-0000-0000-0000-000000000031', '00000000-0000-0000-0000-000000000041', 'agent', '["search_docs"]'::jsonb, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}

	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032")
	questionID := mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000040")
	resolved, err := queries.ResolveCurrentAdhocTurn(
		t.Context(),
		sqlcgen.ResolveCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: questionID, ConversationID: objectids.ConversationID(conversationID.Bytes),
		},
	)
	if err != nil {
		t.Fatalf("resolve application with MCP child: %v", err)
	}
	var tools []map[string]any
	if err := json.Unmarshal([]byte(resolved.ToolsJson), &tools); err != nil {
		t.Fatalf("decode tools: %v", err)
	}
	var application map[string]any
	for _, tool := range tools {
		if tool["type"] == "application" {
			application = tool
			break
		}
	}
	settings, validSettings := application["settings"].(map[string]any)
	if len(tools) != 2 || application["toolkit_name"] != "leaf-agent" ||
		!validSettings || settings["application_version_id"] != objectids.ApplicationVersionIDFromTestNumber(41).String() {
		t.Fatalf("application with MCP child tools=%s", resolved.ToolsJson)
	}

	if _, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: questionID, QuestionMeta: []byte(`{}`),
			QuestionItemID:      mustCurrentPGUUID(t, "30000000-0000-4000-8000-000000000040"),
			UserInput:           "run the attached application without invoking its MCP child",
			ResponseMessageID:   mustCurrentPGUUID(t, "40000000-0000-4000-8000-000000000040"),
			ExecutionGeneration: "20000000-0000-4000-8000-000000000040",
			ExecutionID:         "execution-adhoc-application-mcp-child",
		},
	); err != nil {
		t.Fatalf("insert application with MCP child turn: %v", err)
	}
}

func TestPostgresCurrentAdhocTurnRejectsUnsupportedApplicationParticipantBoundaries(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	resolve := sqlcgen.ResolveCurrentAdhocTurnParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantID{}), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		QuestionID:     mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000038"),
		ConversationID: objectids.ConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000032").Bytes),
	}
	tests := []struct {
		name    string
		apply   string
		restore string
	}{
		{
			name: "cross project child",
			apply: `UPDATE chat_participants
SET entity_meta = jsonb_set(entity_meta, '{project_id}', '"00000000-0000-0000-0000-000000000002"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000030'`,
			restore: `UPDATE chat_participants
SET entity_meta = jsonb_set(entity_meta, '{project_id}', '"00000000-0000-0000-0000-000000000001"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000030'`,
		},
		{
			name: "child internal tools",
			// See the application gate above: catalogue names are admitted
			// now, so the refusal fixture must sit outside the catalogue.
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', '["not_a_platform_tool"]'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
		// The next three fixtures are not more names to refuse: they are the
		// three NON-ARRAY shapes `meta.internal_tools` can hold. Each one has
		// to come back as pgx.ErrNoRows — a classification the caller answers
		// 422 with — and NOT as SQLSTATE 22023 "cannot extract elements from a
		// scalar", which the caller can only answer 500. The negative
		// participant branches of ResolveCurrentAdhocTurn and
		// InsertCurrentAdhocTurn feed the same value to
		// `jsonb_array_elements`, and a bare `OR jsonb_typeof(...) <> 'array'`
		// beside that call is not a guard: PostgreSQL does not promise the
		// arms of an OR are evaluated in written order, so the CASE the
		// positive clauses use is required there too.
		{
			name: "child internal tools scalar string",
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', '"planner"'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
		{
			name: "child internal tools json null",
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', 'null'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
		{
			name: "child internal tools object",
			apply: `UPDATE application_versions
SET meta = jsonb_set(meta, '{internal_tools}', '{"planner": true}'::jsonb)
WHERE id = '00000000-0000-0000-0000-000000000041'`,
			restore: `UPDATE application_versions SET meta = meta - 'internal_tools' WHERE id = '00000000-0000-0000-0000-000000000041'`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := tx.Exec(t.Context(), test.apply); err != nil {
				t.Fatal(err)
			}
			if _, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("resolve error=%v", err)
			}
			_, err := queries.InsertCurrentAdhocTurn(
				t.Context(),
				sqlcgen.InsertCurrentAdhocTurnParams{
					ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
					ConversationID: resolve.ConversationID, ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
					QuestionID: resolve.QuestionID, QuestionMeta: []byte(`{}`),
					QuestionItemID: mustCurrentPGUUID(
						t,
						"30000000-0000-4000-8000-000000000038",
					),
					UserInput: "must fall back",
					ResponseMessageID: mustCurrentPGUUID(
						t,
						"40000000-0000-4000-8000-000000000038",
					),
					ExecutionGeneration: "20000000-0000-4000-8000-000000000038",
					ExecutionID:         "execution-adhoc-unsupported",
				},
			)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("insert error=%v", err)
			}
			if _, err := tx.Exec(t.Context(), test.restore); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := queries.ResolveCurrentAdhocTurn(t.Context(), resolve); err != nil {
		t.Fatalf("bounded leaf application remained rejected after restoring fixtures: %v", err)
	}
}

func TestPostgresCurrentRegenerationResolvesOwnershipAndAtomicallyReusesResponse(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000031"
	responseID := "40000000-0000-4000-8000-000000000031"
	response := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000031", responseID,
		"regenerate this", "execution-original",
	)
	// Main-chat user turns include a persisted context envelope alongside the
	// visible text. The current WebSocket regeneration path ignores that item;
	// typed regeneration must accept the same stored shape while attachments and
	// canvases remain outside this focused contract.
	insertPostgresSupportContext(t, tx, questionID, objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(1).String())
	pending, err := queries.ResolveCurrentRegeneration(
		t.Context(),
		sqlcgen.ResolveCurrentRegenerationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ResponseMessageID: response,
		},
	)
	if err != nil || !pending.ResponseIsStreaming {
		t.Fatalf("resolve streaming response: binding=%+v error=%v", pending, err)
	}
	completePostgresCurrentApplicationTurn(t, tx, response, "discarded answer")
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET meta = jsonb_set(
    COALESCE(meta, '{}'::jsonb),
    '{invoked_skills}',
    '[{"skill_id": "00000000-0000-0000-0000-000000000091", "name": "Discarded skill", "icon_meta": null}]'::jsonb,
    TRUE
)
WHERE id = $1`, response); err != nil {
		t.Fatal(err)
	}
	// A desktop local turn's answer (ADR-0029 decision 5c) carries markers a
	// cloud regeneration must not keep: the answer is no longer the desktop's.
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET meta = meta || '{"executed_by": "desktop", "local_execution_id": "abc",
    "local_work": {"commands": []}, "hitl_exchanges": [{"interrupt_id": "x"}],
    "memories_used": 3, "is_error": false, "workspace_epoch": 2, "workspace_commit": "abc"}'::jsonb
WHERE id = $1`, response); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
INSERT INTO chat_message_trace_step (
    message_group_id, kind, run_id, is_error, has_visible_content
)
SELECT id, 'tool_call', 'discarded-run', FALSE, TRUE
FROM chat_message_group
WHERE id = $1`, response); err != nil {
		t.Fatal(err)
	}

	binding, err := queries.ResolveCurrentRegeneration(
		t.Context(),
		sqlcgen.ResolveCurrentRegenerationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ResponseMessageID: response,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if binding.ResponseIsStreaming || binding.RegenerationKind != "application" || binding.TargetParticipantID != objectids.ParticipantIDFromTestNumber(21) ||
		binding.QuestionID.String() != questionID ||
		binding.ConversationID != objectids.ConversationID(conversationID.Bytes) || binding.UserInput != "regenerate this" {
		t.Fatalf("binding=%+v", binding)
	}
	// #1903: the first answer's turn wrote the question. A later answer to
	// the same question (an addressed agent's) reused it.
	if !binding.QuestionIsOwn {
		t.Fatalf("the first answer's question is its own: %+v", binding.QuestionIsOwn)
	}
	laterAnswer := mustCurrentPGUUID(t, "40000000-0000-4000-8000-000000000032")
	if _, err := tx.Exec(t.Context(), `
INSERT INTO chat_message_group (id, author_participant_id, conversation_id, reply_to_id, meta, created_at, is_streaming)
SELECT $2, '00000000-0000-0000-0000-000000000021', question.conversation_id, question.id, '{}'::jsonb,
       now() AT TIME ZONE 'UTC', FALSE
FROM chat_message_group AS question WHERE question.id = $1::uuid`, questionID, laterAnswer); err != nil {
		t.Fatal(err)
	}
	later, err := queries.ResolveCurrentRegeneration(t.Context(), sqlcgen.ResolveCurrentRegenerationParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ResponseMessageID: laterAnswer,
	})
	if err != nil || later.QuestionIsOwn {
		t.Fatalf("a later answer reuses the question: %+v %v", later.QuestionIsOwn, err)
	}
	// #1944: the turn recorded at start that it wrote the question, and the
	// record beats the heuristic in both directions.
	var recorded *bool
	if err := tx.QueryRow(t.Context(),
		`SELECT (meta ->> 'question_own')::boolean FROM chat_message_group WHERE id = $1`,
		response).Scan(&recorded); err != nil || recorded == nil || !*recorded {
		t.Fatalf("the start did not record question_own=true: %v %v", recorded, err)
	}
	for _, tc := range []struct {
		answer pgtype.UUID
		own    bool
	}{{laterAnswer, true}, {response, false}} {
		if _, err := tx.Exec(t.Context(),
			`UPDATE chat_message_group SET meta = meta || jsonb_build_object('question_own', $2::boolean) WHERE id = $1`,
			tc.answer, tc.own); err != nil {
			t.Fatal(err)
		}
		got, err := queries.ResolveCurrentRegeneration(t.Context(), sqlcgen.ResolveCurrentRegenerationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ResponseMessageID: tc.answer,
		})
		if err != nil || got.QuestionIsOwn != tc.own {
			t.Fatalf("the recorded question_own=%v must win over the heuristic: %+v %v", tc.own, got.QuestionIsOwn, err)
		}
	}
	if _, err := tx.Exec(t.Context(),
		`UPDATE chat_message_group SET meta = meta || '{"question_own": true}'::jsonb WHERE id = $1`, response); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `DELETE FROM chat_message_group WHERE id = $1`, laterAnswer); err != nil {
		t.Fatal(err)
	}
	if _, err := queries.ResolveCurrentRegeneration(
		t.Context(),
		sqlcgen.ResolveCurrentRegenerationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(12)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ResponseMessageID: response,
		},
	); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-user resolution error=%v", err)
	}

	generation := "50000000-0000-4000-8000-000000000031"
	reset, err := queries.ResetCurrentAgentResponse(
		t.Context(),
		sqlcgen.ResetCurrentAgentResponseParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
			ResponseMessageID: response, RegenerationKind: "application",
			ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			ExecutionGeneration: generation, ExecutionID: "execution-regenerated",
			ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if reset.ResponseMessageID != response {
		t.Fatalf("reset=%+v", reset)
	}
	var isStreaming bool
	var taskID, storedGeneration, invokedSkills string
	var items, traces int
	if err := tx.QueryRow(t.Context(), `
SELECT response.is_streaming,
       response.task_id,
       response.meta ->> 'execution_generation',
       COALESCE(response.meta -> 'invoked_skills', '[]'::jsonb)::text,
       (SELECT count(*) FROM chat_message_items WHERE message_group_id = response.id),
       (SELECT count(*) FROM chat_message_trace_step WHERE message_group_id = response.id)
FROM chat_message_group AS response
WHERE response.id = $1`, response).Scan(
		&isStreaming, &taskID, &storedGeneration, &invokedSkills, &items, &traces,
	); err != nil {
		t.Fatal(err)
	}
	if !isStreaming || taskID != "execution-regenerated" || storedGeneration != generation ||
		invokedSkills != "[]" || items != 0 || traces != 0 {
		t.Fatalf("streaming=%v task=%q generation=%q skills=%s items=%d traces=%d",
			isStreaming, taskID, storedGeneration, invokedSkills, items, traces)
	}
	var leftover string
	if err := tx.QueryRow(t.Context(), `
SELECT COALESCE(string_agg(key, ','), '')
FROM chat_message_group AS response, jsonb_object_keys(response.meta) AS key
WHERE response.id = $1
  AND key IN ('executed_by', 'local_execution_id', 'local_work', 'hitl_exchanges', 'memories_used',
              'workspace_epoch', 'workspace_commit')`,
		response).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != "" {
		t.Fatalf("regeneration kept desktop markers: %s", leftover)
	}
}

func completePostgresCurrentApplicationTurn(
	t *testing.T,
	tx pgx.Tx,
	responseID pgtype.UUID,
	content string,
) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
WITH response_group AS (
    UPDATE chat_message_group
    SET is_streaming = FALSE,
        created_at = statement_timestamp() AT TIME ZONE 'UTC'
    WHERE id = $1
    RETURNING id
), response_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id
    , created_at)
    SELECT gen_random_uuid(), 'text_message', 0, '{}'::jsonb, response_group.id, now() AT TIME ZONE 'UTC'
    FROM response_group
    RETURNING id
)
INSERT INTO chat_messages_text (id, content)
SELECT response_item.id, $2
FROM response_item`, responseID, content); err != nil {
		t.Fatal(err)
	}
}

func markPostgresResponseAsSupersededOrphan(
	t *testing.T,
	tx pgx.Tx,
	responseID pgtype.UUID,
) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET is_streaming = TRUE,
    created_at = created_at - INTERVAL '1 hour'
WHERE id = $1`, responseID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresCurrentOutputContinuationResolvesVisibleTextAndConsumesOneSequence(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000061"
	responseID := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000061",
		"40000000-0000-4000-8000-000000000061",
		"Explain durable workers", "execution-output-limited",
	)
	completePostgresCurrentApplicationTurn(t, tx, responseID, "A durable worker stores ")
	if _, err := tx.Exec(t.Context(), `
WITH response AS (
    UPDATE chat_message_group
    SET meta = meta || jsonb_build_object(
        'thread_id', 'thread-output-1',
        'execution_generation', $2::text,
        'output_limit_reached', TRUE,
        'output_limit_sequence', 1
    )
    WHERE id = $1
    RETURNING id
), item AS (
    INSERT INTO chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
    SELECT gen_random_uuid(), 'text_message', 1, '{}'::jsonb, response.id, now() AT TIME ZONE 'UTC'
    FROM response
    RETURNING id
)
INSERT INTO chat_messages_text (id, content)
SELECT item.id, 'progress before acknowledgement.' FROM item`, responseID, questionID); err != nil {
		t.Fatal(err)
	}

	resolve := sqlcgen.ResolveCurrentOutputLimitContinuationParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(12)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
		ResponseMessageID: responseID,
	}
	if _, err := queries.ResolveCurrentOutputLimitContinuation(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-user resolution error=%v", err)
	}
	resolve.ActorUserID = objectids.PG(objectids.UserIDFromTestNumber(11))
	resolved, err := queries.ResolveCurrentOutputLimitContinuation(t.Context(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ContinuationKind != "application" || resolved.UserInput != "Explain durable workers" ||
		resolved.TruncatedContent != "A durable worker stores progress before acknowledgement." ||
		resolved.ThreadID != "thread-output-1" || resolved.ExecutionGeneration != questionID ||
		resolved.OutputLimitSequence != 1 {
		t.Fatalf("resolved=%+v", resolved)
	}

	resume := sqlcgen.ResumeCurrentAgentOutputLimitParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ContinuationKind: "application",
		ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
		ResponseMessageID: responseID, ExecutionGeneration: questionID,
		ThreadID: "thread-output-1", OutputLimitSequence: 2,
		ExecutionID: "execution-output-continued",
	}
	if _, err := queries.ResumeCurrentAgentOutputLimit(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong sequence resume error=%v", err)
	}
	resume.OutputLimitSequence = 1
	row, err := queries.ResumeCurrentAgentOutputLimit(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	if row.ResponseMessageID != responseID || !row.ResponseMessageGroupID.Valid {
		t.Fatalf("resume row=%+v", row)
	}
	if _, err := queries.ResumeCurrentAgentOutputLimit(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("replayed resume error=%v", err)
	}
	if _, err := queries.ResolveCurrentOutputLimitContinuation(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("consumed continuation remained visible: %v", err)
	}

	var isStreaming, hasOutputLimit bool
	var taskID string
	if err := tx.QueryRow(t.Context(), `
SELECT is_streaming, task_id, meta ? 'output_limit_reached'
FROM chat_message_group
WHERE id = $1`, responseID).Scan(&isStreaming, &taskID, &hasOutputLimit); err != nil {
		t.Fatal(err)
	}
	if !isStreaming || taskID != "execution-output-continued" || hasOutputLimit {
		t.Fatalf("streaming=%v task=%q output_limit=%v", isStreaming, taskID, hasOutputLimit)
	}
}

func TestPostgresCurrentSequentialNestedHITLContinuationConsumesExistingResponseAtomically(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000051"
	responseID := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000051",
		"40000000-0000-4000-8000-000000000051",
		"delete the stale branch", "execution-paused",
	)
	if _, err := tx.Exec(t.Context(), `
WITH paused AS (
    UPDATE chat_message_group
    SET is_streaming = FALSE,
        meta = meta || jsonb_build_object(
            'thread_id', 'thread-hitl-1',
            'execution_generation', $2::text,
            'hitl_interrupt', jsonb_build_object(
                'interrupt_id', 'interrupt-root-1',
                'available_actions', jsonb_build_array(
                    'approve', 'reject', 'edit', 'block_with_comment'
                ),
                'tool_name', 'configurations:delete_branch'
            ) || jsonb_build_object(
                'parent_agent_call_id', 'call-pipeline-1',
                'parent_agent_path', jsonb_build_array(
                    jsonb_build_object(
                        'name', 'release-pipeline',
                        'call_id', 'call-pipeline-1'
                    )
                )
            )
        )
    WHERE id = $1
    RETURNING id
)
INSERT INTO chat_message_trace_step (
    id, message_group_id, kind, run_id, tool_name, step_type, text, attrs
)
SELECT '00000000-0000-0000-0000-000000000051', paused.id, 'hitl', 'run-hitl-1', 'configurations:delete_branch',
       'agent_hitl_interrupt', 'Approval required',
       '{"interrupt_id":"interrupt-root-1"}'::jsonb
FROM paused`, responseID, questionID); err != nil {
		t.Fatal(err)
	}

	resolved, err := queries.ResolveCurrentContinuation(
		t.Context(),
		sqlcgen.ResolveCurrentContinuationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
			ResponseMessageID: responseID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ContinuationKind != "application" ||
		resolved.ThreadID != "thread-hitl-1" || resolved.ExecutionGeneration != questionID ||
		resolved.UserInput != "delete the stale branch" {
		t.Fatalf("resolved=%+v", resolved)
	}

	resume := sqlcgen.ResumeCurrentAgentHITLParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(12)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ContinuationKind: "application",
		ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
		ResponseMessageID: responseID, ExecutionGeneration: questionID,
		ThreadID:      "thread-hitl-1",
		HitlDecisions: []byte(`[{"interrupt_id":"interrupt-root-1","action":"approve"}]`),
		ExecutionID:   "execution-resumed",
	}
	if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong actor resume error=%v", err)
	}
	resume.ActorUserID = objectids.PG(objectids.UserIDFromTestNumber(11))
	resume.HitlDecisions = []byte(`[{"interrupt_id":"interrupt-root-1","action":"answer"}]`)
	if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unavailable action resume error=%v", err)
	}
	resume.HitlDecisions = []byte(`[{"interrupt_id":"interrupt-root-1","action":"approve"}]`)
	row, err := queries.ResumeCurrentAgentHITL(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	if row.ResponseMessageID != responseID || !row.ResponseMessageGroupID.Valid {
		t.Fatalf("resume row=%+v", row)
	}
	if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("replayed resume error=%v", err)
	}
	if _, err := queries.ResolveCurrentContinuation(
		t.Context(),
		sqlcgen.ResolveCurrentContinuationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
			ResponseMessageID: responseID,
		},
	); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("resolved continuation remained visible: %v", err)
	}

	var isStreaming, hasPending bool
	var taskID string
	var resolvedIDs []string
	var traceCount int
	if err := tx.QueryRow(t.Context(), `
SELECT response.is_streaming,
       response.task_id,
       response.meta ? 'hitl_interrupt',
       ARRAY(
           SELECT jsonb_array_elements_text(
               COALESCE(response.meta -> 'resolved_hitl_interrupt_ids', '[]'::jsonb)
           )
       ),
       (SELECT count(*) FROM chat_message_trace_step WHERE message_group_id = response.id)
FROM chat_message_group AS response
WHERE response.id = $1`, responseID).Scan(
		&isStreaming, &taskID, &hasPending, &resolvedIDs, &traceCount,
	); err != nil {
		t.Fatal(err)
	}
	if !isStreaming || taskID != "execution-resumed" || hasPending ||
		len(resolvedIDs) != 1 || resolvedIDs[0] != "interrupt-root-1" || traceCount != 1 {
		t.Fatalf(
			"streaming=%v task=%q pending=%v resolved=%v traces=%d",
			isStreaming, taskID, hasPending, resolvedIDs, traceCount,
		)
	}
}

func TestPostgresCurrentParallelHITLContinuationConsumesExactDecisionSetAtomically(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000071"
	responseID := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000071",
		"40000000-0000-4000-8000-000000000071",
		"approve one change and block the other", "execution-parallel-hitl-paused",
	)
	const pending = `[
		{
			"interrupt_id":"interrupt-parallel-1",
			"available_actions":["approve","reject","edit","block_with_comment"],
			"tool_name":"configurations:update_file"
		},
		{
			"interrupt_id":"interrupt-parallel-2",
			"available_actions":["approve","reject","edit","block_with_comment"],
			"tool_name":"configurations:delete_file"
		}
	]`
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = meta || jsonb_build_object(
        'thread_id', 'thread-parallel-hitl-1',
        'execution_generation', $2::text,
        'hitl_interrupt', ($3::jsonb -> 0),
        'hitl_interrupts', $3::jsonb
    )
WHERE id = $1`, responseID, questionID, pending); err != nil {
		t.Fatal(err)
	}

	resolved, err := queries.ResolveCurrentContinuation(
		t.Context(),
		sqlcgen.ResolveCurrentContinuationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
			ResponseMessageID: responseID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	var pendingInterrupts []map[string]any
	if err := json.Unmarshal([]byte(resolved.HitlInterruptsJson), &pendingInterrupts); err != nil {
		t.Fatal(err)
	}
	if len(pendingInterrupts) != 2 {
		t.Fatalf("pending interrupts=%v", pendingInterrupts)
	}

	resume := sqlcgen.ResumeCurrentAgentHITLParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ContinuationKind: "application",
		ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
		ResponseMessageID: responseID, ExecutionGeneration: questionID,
		ThreadID: "thread-parallel-hitl-1", ExecutionID: "execution-parallel-hitl-resumed",
	}
	invalidDecisionSets := [][]byte{
		[]byte(`[{"interrupt_id":"interrupt-parallel-1","action":"approve"}]`),
		[]byte(`[
			{"interrupt_id":"interrupt-parallel-1","action":"approve"},
			{"interrupt_id":"interrupt-parallel-1","action":"reject"}
		]`),
		[]byte(`[
			{"interrupt_id":"interrupt-parallel-1","action":"approve"},
			{"interrupt_id":"interrupt-unknown","action":"reject"}
		]`),
		[]byte(`[
			{"interrupt_id":"interrupt-parallel-1","action":"approve"},
			{"interrupt_id":"interrupt-parallel-2","action":"answer"}
		]`),
	}
	for _, decisions := range invalidDecisionSets {
		resume.HitlDecisions = decisions
		if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("invalid decisions %s error=%v", decisions, err)
		}
	}

	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET meta = jsonb_set(meta, '{hitl_interrupts}', jsonb_build_array($2::jsonb, $2::jsonb))
WHERE id = $1`, responseID, `{
		"interrupt_id":"interrupt-parallel-1",
		"available_actions":["approve","reject","edit","block_with_comment"]
	}`); err != nil {
		t.Fatal(err)
	}
	resume.HitlDecisions = []byte(`[
		{"interrupt_id":"interrupt-parallel-1","action":"approve"},
		{"interrupt_id":"interrupt-parallel-2","action":"block_with_comment","value":"retain for audit"}
	]`)
	if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("duplicate pending interrupts error=%v", err)
	}
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET meta = jsonb_set(meta, '{hitl_interrupts}', $2::jsonb)
WHERE id = $1`, responseID, pending); err != nil {
		t.Fatal(err)
	}

	row, err := queries.ResumeCurrentAgentHITL(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	if row.ResponseMessageID != responseID || !row.ResponseMessageGroupID.Valid {
		t.Fatalf("resume row=%+v", row)
	}
	if _, err := queries.ResumeCurrentAgentHITL(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("replayed resume error=%v", err)
	}

	var isStreaming, hasSingularPending, hasPluralPending bool
	var taskID string
	var resolvedIDs []string
	if err := tx.QueryRow(t.Context(), `
SELECT response.is_streaming,
       response.task_id,
       response.meta ? 'hitl_interrupt',
       response.meta ? 'hitl_interrupts',
       ARRAY(
           SELECT jsonb_array_elements_text(
               COALESCE(response.meta -> 'resolved_hitl_interrupt_ids', '[]'::jsonb)
           )
       )
FROM chat_message_group AS response
WHERE response.id = $1`, responseID).Scan(
		&isStreaming, &taskID, &hasSingularPending, &hasPluralPending, &resolvedIDs,
	); err != nil {
		t.Fatal(err)
	}
	if !isStreaming || taskID != "execution-parallel-hitl-resumed" ||
		hasSingularPending || hasPluralPending ||
		!slices.Equal(resolvedIDs, []string{"interrupt-parallel-1", "interrupt-parallel-2"}) {
		t.Fatalf(
			"streaming=%v task=%q singular_pending=%v plural_pending=%v resolved=%v",
			isStreaming, taskID, hasSingularPending, hasPluralPending, resolvedIDs,
		)
	}
}

func TestPostgresCurrentAuthorizationContinuationConsumesExactDecisionSetAtomically(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000061"
	responseID := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000061",
		"40000000-0000-4000-8000-000000000061",
		"list SharePoint sites", "execution-authorization-paused",
	)
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = meta || jsonb_build_object(
        'thread_id', 'thread-authorization-1',
        'execution_generation', $2::text,
	        'authorization_requests', jsonb_build_array(
	            jsonb_build_object(
	                'interrupt_id', 'mcp_auth_sharepoint-1',
	                'tool_run_id', 'legacy-tool-run-sharepoint-1',
	                'tool_call_id', 'call-sharepoint-search-1',
	                'server_url', 'https://sharepoint.example.test',
                'toolkit_name', 'SharePoint'
            ),
            jsonb_build_object(
                'tool_run_id', 'tool-run-openapi-2',
                'server_url', 'https://openapi.example.test',
                'toolkit_name', 'OpenAPI'
            )
        )
    )
WHERE id = $1`, responseID, questionID); err != nil {
		t.Fatal(err)
	}

	resolve := sqlcgen.ResolveCurrentAuthorizationContinuationParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
		ResponseMessageID: responseID, AuthorizationRequestID: "mcp_auth_sharepoint-1",
	}
	if _, err := queries.ResolveCurrentAuthorizationContinuation(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ambiguous sibling authorization resolve error=%v", err)
	}
	resolve.AuthorizationRequestID = ""
	resolved, err := queries.ResolveCurrentAuthorizationContinuation(t.Context(), resolve)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ContinuationKind != "application" ||
		resolved.ThreadID != "thread-authorization-1" ||
		resolved.ExecutionGeneration != questionID ||
		resolved.UserInput != "list SharePoint sites" ||
		!json.Valid([]byte(resolved.AuthorizationRequestsJson)) {
		t.Fatalf("resolved=%+v", resolved)
	}
	resolve.ActorUserID = objectids.PG(objectids.UserIDFromTestNumber(12))
	if _, err := queries.ResolveCurrentAuthorizationContinuation(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong actor resolve error=%v", err)
	}
	resolve.ActorUserID = objectids.PG(objectids.UserIDFromTestNumber(11))
	resolve.AuthorizationRequestID = "tool-run-missing"
	if _, err := queries.ResolveCurrentAuthorizationContinuation(t.Context(), resolve); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong request resolve error=%v", err)
	}

	resume := sqlcgen.ResumeCurrentAgentAuthorizationParams{
		ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(12)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ContinuationKind: "application",
		ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
		ResponseMessageID: responseID, ExecutionGeneration: questionID,
		ThreadID: "thread-authorization-1",
		HitlDecisions: []byte(`[
  {"interrupt_id":"mcp_auth_sharepoint-1","tool_call_id":"call-sharepoint-search-1","guardrail_type":"mcp_auth","action":"authorize"},
  {"interrupt_id":"tool-run-openapi-2","guardrail_type":"mcp_auth","action":"skip"}
]`),
		ExecutionID: "execution-authorization-resumed",
	}
	if _, err := queries.ResumeCurrentAgentAuthorization(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong actor resume error=%v", err)
	}
	resume.ActorUserID = objectids.PG(objectids.UserIDFromTestNumber(11))
	resume.HitlDecisions = bytes.Replace(resume.HitlDecisions, []byte(`"authorize"`), []byte(`"approve"`), 1)
	if _, err := queries.ResumeCurrentAgentAuthorization(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unsupported action resume error=%v", err)
	}
	resume.HitlDecisions = bytes.Replace(resume.HitlDecisions, []byte(`"approve"`), []byte(`"authorize"`), 1)
	row, err := queries.ResumeCurrentAgentAuthorization(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	if row.ResponseMessageID != responseID || !row.ResponseMessageGroupID.Valid {
		t.Fatalf("resume row=%+v", row)
	}
	if _, err := queries.ResumeCurrentAgentAuthorization(t.Context(), resume); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("replayed resume error=%v", err)
	}

	var isStreaming, hasPending bool
	var taskID string
	var resolvedIDs []string
	if err := tx.QueryRow(t.Context(), `
SELECT response.is_streaming,
       response.task_id,
       response.meta ? 'authorization_requests',
       ARRAY(
           SELECT jsonb_array_elements_text(
               COALESCE(response.meta -> 'resolved_authorization_request_ids', '[]'::jsonb)
           )
       )
FROM chat_message_group AS response
WHERE response.id = $1`, responseID).Scan(
		&isStreaming, &taskID, &hasPending, &resolvedIDs,
	); err != nil {
		t.Fatal(err)
	}
	if !isStreaming || taskID != "execution-authorization-resumed" || hasPending ||
		len(resolvedIDs) != 2 || resolvedIDs[0] != "mcp_auth_sharepoint-1" ||
		resolvedIDs[1] != "tool-run-openapi-2" {
		t.Fatalf("streaming=%v task=%q pending=%v resolved=%v",
			isStreaming, taskID, hasPending, resolvedIDs)
	}
}

// TestPostgresCurrentAuthorizationContinuationClassifiesNonArrayRequests holds
// the authorization pair to the same contract every other refusal here obeys:
// a response whose `meta.authorization_requests` is not an array must come back
// as pgx.ErrNoRows — a classification the caller answers 422 — and never as a
// database error, which it can only answer 500.
//
// The distinction is not theoretical for these two queries. Their type test
// (`AND jsonb_typeof(response.meta -> 'authorization_requests') = 'array'`) is
// a SIBLING qual, and PostgreSQL costs and reorders the quals of an AND
// (order_qual_clauses); on PostgreSQL 16 the length test was already being
// evaluated first, so each of the three shapes below raised SQLSTATE 22023
// ("cannot get array length of a scalar" / "of a non-array") straight through
// this path. Every array function in both queries now reads a CASE-materialized
// value instead, so the type test decides the answer rather than deciding
// whether the statement survives.
func TestPostgresCurrentAuthorizationContinuationClassifiesNonArrayRequests(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000062"
	responseID := insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000062",
		"40000000-0000-4000-8000-000000000062",
		"list SharePoint sites", "execution-authorization-nonarray",
	)

	for _, shape := range []struct {
		name  string
		value string
	}{
		{name: "json null", value: `null`},
		{name: "scalar string", value: `"mcp_auth_sharepoint-1"`},
		{name: "object", value: `{"interrupt_id": "mcp_auth_sharepoint-1"}`},
		// An empty array is a valid array and still has to be refused, by the
		// BETWEEN rather than by the type test — the branch the CASE's ELSE arm
		// lands on, so this pins that the guard refuses rather than admits.
		{name: "empty array", value: `[]`},
	} {
		t.Run(shape.name, func(t *testing.T) {
			if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = meta || jsonb_build_object(
        'thread_id', 'thread-authorization-nonarray',
        'execution_generation', $2::text,
        'authorization_requests', $3::jsonb
    )
WHERE id = $1`, responseID, questionID, shape.value); err != nil {
				t.Fatal(err)
			}

			resolve := sqlcgen.ResolveCurrentAuthorizationContinuationParams{
				ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
				ResponseMessageID: responseID, AuthorizationRequestID: "",
			}
			if _, err := queries.ResolveCurrentAuthorizationContinuation(
				t.Context(), resolve,
			); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("resolve error=%v", err)
			}
			// The single-request selector reaches a second array_length and an
			// element scan, so it is exercised separately.
			resolve.AuthorizationRequestID = "mcp_auth_sharepoint-1"
			if _, err := queries.ResolveCurrentAuthorizationContinuation(
				t.Context(), resolve,
			); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("targeted resolve error=%v", err)
			}

			resume := sqlcgen.ResumeCurrentAgentAuthorizationParams{
				ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
				ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
				ContinuationKind:    "application",
				ConversationID:      objectids.ConversationID(conversationID.Bytes),
				QuestionID:          mustCurrentPGUUID(t, questionID),
				ResponseMessageID:   responseID,
				ExecutionGeneration: questionID,
				ThreadID:            "thread-authorization-nonarray",
				HitlDecisions: []byte(`[
  {"interrupt_id":"mcp_auth_sharepoint-1","tool_call_id":"call-sharepoint-search-1","guardrail_type":"mcp_auth","action":"authorize"}
]`),
				ExecutionID: "execution-authorization-nonarray-resumed",
			}
			if _, err := queries.ResumeCurrentAgentAuthorization(
				t.Context(), resume,
			); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("resume error=%v", err)
			}
		})
	}

	// A real pending array still resolves: the guard refused the shapes above
	// on their shape, not by refusing everything.
	if _, err := tx.Exec(t.Context(), `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = meta || jsonb_build_object(
        'thread_id', 'thread-authorization-nonarray',
        'execution_generation', $2::text,
        'authorization_requests', jsonb_build_array(
            jsonb_build_object(
                'interrupt_id', 'mcp_auth_sharepoint-1',
                'tool_call_id', 'call-sharepoint-search-1',
                'server_url', 'https://sharepoint.example.test',
                'toolkit_name', 'SharePoint'
            )
        )
    )
WHERE id = $1`, responseID, questionID); err != nil {
		t.Fatal(err)
	}
	resolved, err := queries.ResolveCurrentAuthorizationContinuation(
		t.Context(),
		sqlcgen.ResolveCurrentAuthorizationContinuationParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), ConversationID: objectids.ConversationID(conversationID.Bytes),
			ResponseMessageID: responseID, AuthorizationRequestID: "",
		},
	)
	if err != nil {
		t.Fatalf("array authorization request remained refused: %v", err)
	}
	if !json.Valid([]byte(resolved.AuthorizationRequestsJson)) {
		t.Fatalf("resolved=%+v", resolved)
	}
}

func insertPostgresSupportContext(
	t *testing.T,
	tx pgx.Tx,
	questionID string,
	userID objectids.UserID,
	projectID string,
) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
WITH context_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id
    , created_at)
    SELECT gen_random_uuid(), 'context_message', -1, '{}'::jsonb, message_group.id, now() AT TIME ZONE 'UTC'
    FROM chat_message_group AS message_group
    WHERE message_group.id = $1::uuid
    RETURNING id
)
INSERT INTO chat_messages_context (id, context_data, context_type)
SELECT context_item.id,
       jsonb_build_object('user_id', $2::uuid, 'project_id', $3::text),
       'support_assistant_context'
FROM context_item`, questionID, userID, projectID); err != nil {
		t.Fatal(err)
	}
}

func mustCurrentPGUUID(t *testing.T, value string) pgtype.UUID {
	t.Helper()
	result, err := currentPGUUID(value)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func insertPostgresCurrentApplicationTurn(
	t *testing.T,
	queries *sqlcgen.Queries,
	conversationID pgtype.UUID,
	questionIDRaw,
	questionItemIDRaw,
	responseIDRaw,
	input,
	executionID string,
) pgtype.UUID {
	t.Helper()
	return insertPostgresCurrentApplicationTurnIn(t, queries, objectids.ProjectIDFromTestNumber(1), conversationID,
		questionIDRaw, questionItemIDRaw, responseIDRaw, input, executionID)
}

// insertPostgresCurrentApplicationTurnIn is insertPostgresCurrentApplicationTurn
// in another project: the one whose tenant schema the transaction is bound to.
func insertPostgresCurrentApplicationTurnIn(
	t *testing.T,
	queries *sqlcgen.Queries,
	project objectids.ProjectID,
	conversationID pgtype.UUID,
	questionIDRaw,
	questionItemIDRaw,
	responseIDRaw,
	input,
	executionID string,
) pgtype.UUID {
	t.Helper()
	questionID, _ := currentPGUUID(questionIDRaw)
	questionItemID, _ := currentPGUUID(questionItemIDRaw)
	responseID, _ := currentPGUUID(responseIDRaw)
	row, err := queries.InsertCurrentApplicationTurn(
		t.Context(),
		sqlcgen.InsertCurrentApplicationTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)),
			ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationID: objectids.ApplicationIDFromTestNumber(31),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(project),
			QuestionID: questionID, QuestionMeta: []byte(`{}`),
			QuestionItemID: questionItemID, UserInput: input,
			ResponseMessageID: responseID, ExecutionGeneration: questionIDRaw,
			ExecutionID: executionID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return row.ResponseMessageID
}

func insertPostgresCurrentAdhocTurn(
	t *testing.T,
	queries *sqlcgen.Queries,
	conversationID pgtype.UUID,
	questionIDRaw,
	questionItemIDRaw,
	responseIDRaw,
	input,
	executionID string,
) pgtype.UUID {
	t.Helper()
	row, err := queries.InsertCurrentAdhocTurn(
		t.Context(),
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(23)),
			ConversationID: objectids.ConversationID(conversationID.Bytes), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)),
			QuestionID: mustCurrentPGUUID(t, questionIDRaw), QuestionMeta: []byte(`{}`),
			QuestionItemID: mustCurrentPGUUID(t, questionItemIDRaw), UserInput: input,
			ResponseMessageID:   mustCurrentPGUUID(t, responseIDRaw),
			ExecutionGeneration: questionIDRaw, ExecutionID: executionID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return row.ResponseMessageID
}

// createCurrentAgentContinuationTables used to create the legacy-owned tables
// that the agent seeds need. The converted catalog has every one of them, so it
// only proves that the database is converted. A caller that still runs it can
// drop the call.
func createCurrentAgentContinuationTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var kind string
	if err := pool.QueryRow(t.Context(), `
SELECT data_type FROM information_schema.columns
WHERE table_schema = $1 AND table_name = 'applications' AND column_name = 'id'`, postgresIntegrationSchema).Scan(&kind); err != nil || kind != "uuid" {
		t.Fatalf("the agent tables are missing or not converted (applications.id is %q): %v", kind, err)
	}
}

// The ids that seedCurrentAgentContinuationSchema writes. The other tests of the
// package name the same objects by their test numbers.
var (
	continuationAgentID          = objectids.ApplicationIDFromTestNumber(31)
	continuationVersionID        = objectids.ApplicationVersionIDFromTestNumber(41)
	continuationToolkitID        = objectids.ToolkitIDFromTestNumber(51)
	continuationSkillID          = objectids.SkillIDFromTestNumber(61)
	continuationSkillVersionID   = objectids.SkillVersionIDFromTestNumber(71)
	continuationConversationID   = objectids.ConversationID(uuid.MustParse("10000000-0000-4000-8000-000000000031"))
	continuationAdhocChatID      = objectids.ConversationID(uuid.MustParse("10000000-0000-4000-8000-000000000032"))
	continuationAuthorUserNumber = objectids.UserIDFromTestNumber(11)
)

// seedCurrentAgentContinuationSchema puts the agent fixtures of the
// continuation tests into the default project of a converted database
// (newMigratedPostgresIntegrationPool): a parent agent with a version, a toolkit,
// a skill with a version and the link of the skill to the agent version, and two
// chats with their participants. The tables are the product's own; nothing is
// created here. Ids are typed GUIDs (continuationAgentID and the others above).
func seedCurrentAgentContinuationSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedCurrentAgentContinuationSchemaIn(t, pool, postgresIntegrationTenantID)
}

// seedCurrentAgentContinuationSchemaIn is the same fixture in another project.
// A test whose code appends to the security audit chain needs a project with a
// version 4 GUID (auditedProject): the chain refuses the test GUID
// 00000000-0000-0000-0000-000000000001 of the default project.
func seedCurrentAgentContinuationSchemaIn(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID) {
	t.Helper()
	createCurrentAgentContinuationTables(t, pool)
	db := dbtest.On(pool)
	db.CreateProject(t, project, "continuation fixture")
	db.SeedAgent(t, project, dbtest.AgentSeed{
		ID: continuationAgentID, VersionID: continuationVersionID, Name: "Parent Agent", Description: "Parent agent fixture",
		VersionName: "base", Type: "agent", Instructions: "Be concise", AuthorID: continuationAuthorUserNumber,
		LLMSettings: json.RawMessage(`{"model_name":"test"}`),
	})
	db.SeedChat(t, project, dbtest.ChatSeed{ID: continuationConversationID, Name: "continuation", Source: "agent", AuthorID: continuationAuthorUserNumber})
	db.SeedToolkit(t, project, dbtest.ToolkitSeed{
		ID: continuationToolkitID, Name: "product", Type: "aha", Description: "Aha product access",
		Settings: json.RawMessage(`{"selected_tools":["list_products"]}`), AuthorID: continuationAuthorUserNumber,
	})
	db.SeedSkill(t, project, dbtest.SkillSeed{
		ID: continuationSkillID, VersionID: continuationSkillVersionID, Name: "release-proof", Description: "Release proof skill",
		Instructions: "Return RELEASE-PROOF", VersionMeta: json.RawMessage(`{"icon_meta":{"icon":"proof"}}`),
	})
	db.SeedChat(t, project, dbtest.ChatSeed{
		ID: continuationAdhocChatID, Name: "ad-hoc continuation", Source: "elitea", AuthorID: continuationAuthorUserNumber,
		Instructions: "Conversation instructions",
		Meta:         json.RawMessage(`{"default_instructions":"User defaults","persona":"qa","steps_limit":12,"internal_tools":["internal_mcp"]}`),
	})
	schema := db.Schema(project)
	agent, projectText, version := continuationAgentID.String(), project.String(), continuationVersionID.String()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO %[1]s.chat_participants (id, entity_name, entity_meta) VALUES
    ('00000000-0000-0000-0000-000000000020', 'user', '{"id":"00000000-0000-0000-0000-000000000011"}'::jsonb),
    ('00000000-0000-0000-0000-000000000021', 'application', jsonb_build_object('id', $1::text, 'project_id', $2::text))`,
			[]any{agent, projectText}},
		{`INSERT INTO %[1]s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ($1, '00000000-0000-0000-0000-000000000020', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000021', jsonb_build_object('version_id', $2::text, 'variables', '[]'::jsonb), now() AT TIME ZONE 'UTC')`,
			[]any{continuationConversationID, version}},
		{`INSERT INTO %[1]s.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
    VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`,
			[]any{continuationVersionID, continuationSkillID, continuationSkillVersionID}},
		{`INSERT INTO %[1]s.chat_participants (id, entity_name, entity_meta, meta) VALUES
    ('00000000-0000-0000-0000-000000000023', 'dummy', '{}'::jsonb, '{"name":"EliteA"}'),
    ('00000000-0000-0000-0000-000000000024', 'toolkit', jsonb_build_object('id', $1::text, 'project_id', $2::text), '{"name":"product"}'),
    ('00000000-0000-0000-0000-000000000030', 'application', jsonb_build_object('id', $3::text, 'project_id', $2::text),
     '{"name":"leaf-agent","description":"Read-only child agent","agent_type":"agent"}')`,
			[]any{continuationToolkitID.String(), projectText, agent}},
		{`INSERT INTO %[1]s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ($1, '00000000-0000-0000-0000-000000000020', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000023', jsonb_build_object('llm_settings', jsonb_build_object('model_name', 'saved', 'model_project_id', $2::text, 'max_tokens', 1024)), now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000024', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000030', jsonb_build_object('version_id', $3::text, 'variables', '[]'::jsonb, 'agent_type', 'agent'), now() AT TIME ZONE 'UTC')`,
			[]any{continuationAdhocChatID, projectText, version}},
	} {
		if _, err := pool.Exec(t.Context(), fmt.Sprintf(statement.sql, schema), statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// issue 980: an EDITED regeneration rewrites the question's stored text inside
// the same transaction that resets the answer.
//
// Three claims, because three different things could go wrong and each looks
// the same from the transcript: the text is really rewritten (not merely
// accepted), the question's `updated_at` is stamped (so the row states when it
// changed, the way #975 made the answer do), and an item that belongs to a
// DIFFERENT question matches nothing — a client naming the wrong item must be
// refused, never applied to whatever row the uuid happens to hit.
func TestPostgresCurrentRegenerationRewritesTheEditedQuestion(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	queries := sqlcgen.New(tx)
	// The one conversation this schema seeds (`seedCurrentAgentContinuationSchema`).
	conversationID := mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031")
	questionID := "20000000-0000-4000-8000-000000000041"
	responseID := "40000000-0000-4000-8000-000000000041"
	insertPostgresCurrentApplicationTurn(
		t, queries, conversationID, questionID,
		"30000000-0000-4000-8000-000000000041", responseID,
		"the original question", "execution-original",
	)

	readQuestion := func() (string, bool) {
		t.Helper()
		var content string
		var stamped bool
		if err := tx.QueryRow(t.Context(), `
SELECT text_item.content, question.updated_at IS NOT NULL
FROM chat_message_group AS question
JOIN chat_message_items AS item ON item.message_group_id = question.id AND item.item_type = 'text_message'
JOIN chat_messages_text AS text_item ON text_item.id = item.id
WHERE question.id = $1`, mustCurrentPGUUID(t, questionID)).Scan(&content, &stamped); err != nil {
			t.Fatal(err)
		}
		return content, stamped
	}

	if content, stamped := readQuestion(); content != "the original question" || stamped {
		t.Fatalf("seeded question content=%q stamped=%v", content, stamped)
	}

	// The item the question really carries — the ordinary edit.
	var itemUUID pgtype.UUID
	if err := tx.QueryRow(t.Context(), `
SELECT item.id
FROM chat_message_group AS question
JOIN chat_message_items AS item ON item.message_group_id = question.id AND item.item_type = 'text_message'
WHERE question.id = $1`, mustCurrentPGUUID(t, questionID)).Scan(&itemUUID); err != nil {
		t.Fatal(err)
	}

	if _, err := queries.RewriteCurrentAgentQuestionText(
		t.Context(),
		sqlcgen.RewriteCurrentAgentQuestionTextParams{
			ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ItemUuid: itemUUID, Content: "the rewritten question",
		},
	); err != nil {
		t.Fatalf("rewrite by item id: %v", err)
	}
	if content, stamped := readQuestion(); content != "the rewritten question" || !stamped {
		t.Fatalf("after the rewrite content=%q stamped=%v", content, stamped)
	}

	// No item named: the question's own first text item is the target, which is
	// the shape a question the browser is still holding produces.
	zeroUUID := pgtype.UUID{Valid: true}
	if _, err := queries.RewriteCurrentAgentQuestionText(
		t.Context(),
		sqlcgen.RewriteCurrentAgentQuestionTextParams{
			ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ItemUuid: zeroUUID, Content: "rewritten without an item id",
		},
	); err != nil {
		t.Fatalf("rewrite without an item id: %v", err)
	}
	if content, _ := readQuestion(); content != "rewritten without an item id" {
		t.Fatalf("content=%q", content)
	}

	// An item id that is not this question's matches nothing, and the question
	// is left exactly as it was. `pgx.ErrNoRows` is what the repository turns
	// into the invalid-request error the route renders as 400.
	foreignItem := mustCurrentPGUUID(t, "60000000-0000-4000-8000-000000000041")
	if _, err := queries.RewriteCurrentAgentQuestionText(
		t.Context(),
		sqlcgen.RewriteCurrentAgentQuestionTextParams{
			ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), ItemUuid: foreignItem, Content: "must not be written",
		},
	); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a foreign item must match nothing, got %v", err)
	}
	if content, _ := readQuestion(); content != "rewritten without an item id" {
		t.Fatalf("a refused rewrite must leave the question alone, got %q", content)
	}

	// Another user cannot rewrite this question either — the same ownership
	// gate the reset applies.
	if _, err := queries.RewriteCurrentAgentQuestionText(
		t.Context(),
		sqlcgen.RewriteCurrentAgentQuestionTextParams{
			ConversationID: objectids.ConversationID(conversationID.Bytes), QuestionID: mustCurrentPGUUID(t, questionID),
			ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(12)), ItemUuid: zeroUUID, Content: "must not be written",
		},
	); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-user rewrite error=%v", err)
	}
	if content, _ := readQuestion(); content != "rewritten without an item id" {
		t.Fatalf("content=%q", content)
	}
}
