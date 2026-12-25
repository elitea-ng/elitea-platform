package repos

import (
	"context"
	"errors"
	"log/slog"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// invalidToolkitNamesSQL is the second column of the two turn diagnoses: the
// toolkits that make the code 'toolkit_invalid', as the chat names them. Its
// condition is the one of that branch; $4 is the conversation's project id.
const invalidToolkitNamesSQL = `ARRAY(
    SELECT COALESCE(NULLIF(btrim(p.meta ->> 'name'), ''), NULLIF(btrim(t.name), ''),
                    'toolkit ' || COALESCE(p.entity_meta ->> 'id', 'without an ID'))
    FROM conversation AS c
    JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
    JOIN chat_participants AS p
      ON p.id = m.participant_id AND p.entity_name = 'toolkit'
    LEFT JOIN elitea_tools AS t ON t.id::text = p.entity_meta ->> 'id'
    WHERE p.entity_meta ->> 'project_id' IS DISTINCT FROM ($4::uuid)::text
       OR COALESCE(p.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
       OR t.type = 'application'
    ORDER BY p.seq
    LIMIT 3
)::text[]
`

// diagnoseCurrentApplicationTurnSQL answers WHICH condition of
// ResolveCurrentApplicationTurn (agent_chat.sql) made it return no row.
//
// That query is one statement with about twenty-five ways to match nothing,
// and an empty result says none of them. The people who hit it see a 422 and
// cannot read the server log, so a refusal used to be unanswerable. This runs
// only AFTER a refusal, inside the same read-only transaction, so a healthy
// start never pays for it.
//
// The branches are ORDERED the way a person would debug it: is the
// conversation there, is the caller in it, is the agent in it, is the agent
// usable from this project, and only then the conversation-state gates. The
// first branch that is true names the reason; the codes map to fixed sentences
// below. A branch must stay in step with the same condition of the resolver --
// the integration test seeds each one.
//
// Parameters: $1 conversation uuid, $2 caller user id, $3 target participant
// id, $4 conversation's project id, $5 catalogue (public) project id,
// $6 question uuid, $7 the authorable internal tool names
// (currentAuthorableInternalTools, the list the resolver SQL also carries; a
// test keeps the two equal).
//
// The conversation is looked up by uuid alone because chat_conversations is a
// TENANT table: the transaction is bound to the caller's project, so a
// conversation of another project is not visible here and reads as missing.
const diagnoseCurrentApplicationTurnSQL = `
WITH conversation AS (
    SELECT c.id, c.meta
    FROM chat_conversations AS c
    WHERE c.id = $1::uuid
),
target AS (
    SELECT p.id AS participant_id,
           p.entity_name,
           CASE WHEN p.entity_meta ->> 'project_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN (p.entity_meta ->> 'project_id')::uuid END AS project_id,
           CASE WHEN p.entity_meta ->> 'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN (p.entity_meta ->> 'id')::uuid END AS application_id,
           CASE WHEN m.entity_settings ->> 'version_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN (m.entity_settings ->> 'version_id')::uuid END AS version_id
    FROM conversation AS c
    JOIN chat_participant_mapping AS m
      ON m.conversation_id = c.id AND m.participant_id = $3::uuid
    JOIN chat_participants AS p ON p.id = m.participant_id
)
SELECT CASE
    WHEN NOT EXISTS (SELECT 1 FROM conversation)
        OR NOT EXISTS (
            SELECT 1
            FROM conversation AS c
            JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
            JOIN chat_participants AS p
              ON p.id = m.participant_id AND p.entity_name = 'user'
             AND p.entity_meta ->> 'id' = $2::uuid::text
        ) THEN 'conversation_missing'
    WHEN NOT EXISTS (SELECT 1 FROM target)
        THEN 'agent_not_in_conversation'
    WHEN EXISTS (SELECT 1 FROM target WHERE entity_name = 'llm')
        THEN 'model_participant'
    WHEN NOT EXISTS (SELECT 1 FROM target WHERE entity_name = 'application')
        THEN 'participant_not_agent'
    WHEN EXISTS (
        SELECT 1 FROM target
        WHERE project_id IS DISTINCT FROM $4::uuid
          AND project_id IS DISTINCT FROM $5::uuid
    ) THEN 'foreign_project'
    WHEN EXISTS (
        SELECT 1 FROM target
        WHERE project_id = $4::uuid
          AND NOT EXISTS (
              SELECT 1 FROM application_versions AS v
              WHERE v.id = target.version_id AND v.application_id = target.application_id
          )
    ) THEN 'version_missing'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c,
             LATERAL jsonb_array_elements(
                 CASE WHEN jsonb_typeof(c.meta -> 'internal_tools') = 'array'
                      THEN c.meta -> 'internal_tools' ELSE '[]'::jsonb END
             ) AS tool(value)
        WHERE jsonb_typeof(tool.value) <> 'string'
           OR tool.value #>> '{}' <> ALL ($7::text[])
    ) OR EXISTS (
        SELECT 1 FROM conversation AS c
        WHERE c.meta ? 'internal_tools' AND jsonb_typeof(c.meta -> 'internal_tools') <> 'array'
    ) THEN 'conversation_internal_tools'
    WHEN EXISTS (
        SELECT 1
        FROM target
        JOIN application_versions AS v ON v.id = target.version_id
        CROSS JOIN LATERAL jsonb_array_elements(
            CASE WHEN jsonb_typeof(v.meta::jsonb -> 'internal_tools') = 'array'
                 THEN v.meta::jsonb -> 'internal_tools' ELSE '[]'::jsonb END
        ) AS tool(value)
        WHERE jsonb_typeof(tool.value) <> 'string'
           OR tool.value #>> '{}' <> ALL ($7::text[])
    ) OR EXISTS (
        SELECT 1
        FROM target
        JOIN application_versions AS v ON v.id = target.version_id
        WHERE v.meta::jsonb ? 'internal_tools'
          AND jsonb_typeof(v.meta::jsonb -> 'internal_tools') <> 'array'
    ) THEN 'agent_internal_tools'
    WHEN EXISTS (
        SELECT 1 FROM conversation AS c
        WHERE COALESCE(c.meta #>> '{context_analytics,last_summarization,summary_content}', '') <> ''
    ) THEN 'conversation_summarized'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.entity_name = 'toolkit'
        LEFT JOIN elitea_tools AS t ON t.id::text = p.entity_meta ->> 'id'
        WHERE p.entity_meta ->> 'project_id' IS DISTINCT FROM ($4::uuid)::text
           OR COALESCE(p.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
           OR t.type = 'application'
    ) THEN 'toolkit_invalid'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_message_group AS pending ON pending.conversation_id = c.id
        WHERE pending.is_streaming
          AND NOT EXISTS (
              SELECT 1 FROM chat_message_group AS newer
              WHERE newer.conversation_id = pending.conversation_id
                AND newer.reply_to_id IS NOT NULL
                AND (newer.created_at > pending.created_at
                     OR (newer.created_at = pending.created_at AND newer.seq > pending.seq))
          )
          AND NOT EXISTS (
              SELECT 1 FROM chat_message_group AS retried
              WHERE retried.id = pending.reply_to_id AND retried.id = $6::uuid
          )
    ) THEN 'answer_in_progress'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_message_group AS g ON g.conversation_id = c.id
        JOIN chat_message_items AS i ON i.message_group_id = g.id
        WHERE i.item_type = 'context_message'
          AND NOT EXISTS (
              SELECT 1
              FROM chat_messages_context AS ctx
              WHERE ctx.id = i.id
                AND ctx.context_type = 'support_assistant_context'
                AND jsonb_typeof(ctx.context_data) = 'object'
                AND ctx.context_data ->> 'user_id' = $2::uuid::text
                AND ctx.context_data ->> 'project_id' = ($4::uuid)::text
                AND ctx.context_data - 'user_id' - 'project_id' = '{}'::jsonb
          )
    ) THEN 'context_message'
    ELSE 'unknown'
END, ` + invalidToolkitNamesSQL

// currentApplicationTurnRefusal is the error for a resolve that found no row.
// A diagnosis that itself fails (or finds nothing) falls back to the generic
// reason: naming the wrong cause is worse than naming none.
//
// The diagnostic runs inside a SAVEPOINT: a failing statement aborts the
// surrounding transaction (SQLSTATE 25P02) for every later statement, and the
// caller's transaction must survive a diagnostic that cannot run. The failure
// is logged (error only, no conversation data).
func currentApplicationTurnRefusal(
	ctx context.Context,
	tx sqlExecutor,
	conversationUUID pgtype.UUID,
	actorUserID objectids.UserID,
	targetParticipantID objectids.ParticipantID,
	projectID objectids.ProjectID,
	catalogueProjectID objectids.ProjectID,
	questionID pgtype.UUID,
) error {
	return runDiagnosisSavepoint(ctx, tx, func() (string, []string, error) {
		var code string
		var toolkits []string
		err := tx.QueryRow(
			ctx, diagnoseCurrentApplicationTurnSQL,
			conversationUUID, actorUserID, targetParticipantID,
			projectID, catalogueProjectID, questionID,
			authorableInternalToolNames(),
		).Scan(&code, &toolkits)
		return code, toolkits, err
	})
}

const diagnoseCurrentAdhocTurnSQL = `
WITH conversation AS (
    SELECT c.id, c.meta
    FROM chat_conversations AS c
    WHERE c.id = $1::uuid
)
SELECT CASE
    WHEN NOT EXISTS (SELECT 1 FROM conversation)
        OR NOT EXISTS (
            SELECT 1
            FROM conversation AS c
            JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
            JOIN chat_participants AS p
              ON p.id = m.participant_id AND p.entity_name = 'user'
             AND p.entity_meta ->> 'id' = $2::uuid::text
        ) THEN 'conversation_missing'
    WHEN $3::uuid <> '00000000-0000-0000-0000-000000000000'::uuid AND EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.id = $3::uuid AND p.entity_name = 'llm'
    ) THEN 'model_participant'
    WHEN NOT EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.entity_name = 'dummy'
         AND ($3::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR p.id = $3::uuid)
    ) THEN 'dummy_participant_missing'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c,
             LATERAL jsonb_array_elements(
                 CASE WHEN jsonb_typeof(c.meta -> 'internal_tools') = 'array'
                      THEN c.meta -> 'internal_tools' ELSE '[]'::jsonb END
             ) AS tool(value)
        WHERE jsonb_typeof(tool.value) <> 'string'
           OR tool.value #>> '{}' <> ALL ($6::text[])
    ) OR EXISTS (
        SELECT 1 FROM conversation AS c
        WHERE c.meta ? 'internal_tools' AND jsonb_typeof(c.meta -> 'internal_tools') <> 'array'
    ) THEN 'conversation_internal_tools'
    WHEN EXISTS (
        SELECT 1 FROM conversation AS c
        WHERE COALESCE(c.meta #>> '{context_analytics,last_summarization,summary_content}', '') <> ''
    ) THEN 'conversation_summarized'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.entity_name = 'llm'
    ) THEN 'model_participant'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p ON p.id = m.participant_id
        WHERE p.entity_name NOT IN ('user', 'dummy', 'toolkit', 'application')
    ) THEN 'participant_not_agent'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.entity_name = 'toolkit'
        LEFT JOIN elitea_tools AS t ON t.id::text = p.entity_meta ->> 'id'
        WHERE p.entity_meta ->> 'project_id' IS DISTINCT FROM ($4::uuid)::text
           OR COALESCE(p.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
           OR t.type = 'application'
    ) THEN 'toolkit_invalid'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_participant_mapping AS m ON m.conversation_id = c.id
        JOIN chat_participants AS p
          ON p.id = m.participant_id AND p.entity_name = 'application'
        LEFT JOIN application_versions AS v
          ON v.application_id::text = p.entity_meta ->> 'id'
         AND v.id::text = m.entity_settings ->> 'version_id'
        WHERE p.entity_meta ->> 'project_id' IS DISTINCT FROM ($4::uuid)::text
           OR COALESCE(p.meta ->> 'name', '') = ''
           OR v.id IS NULL
           OR jsonb_typeof(COALESCE(v.meta::jsonb -> 'internal_tools', '[]'::jsonb)) <> 'array'
           OR EXISTS (
               SELECT 1
               FROM jsonb_array_elements(
                   CASE WHEN jsonb_typeof(COALESCE(v.meta::jsonb -> 'internal_tools', '[]'::jsonb)) = 'array'
                        THEN COALESCE(v.meta::jsonb -> 'internal_tools', '[]'::jsonb) ELSE '[]'::jsonb END
               ) AS tool(value)
               WHERE jsonb_typeof(tool.value) <> 'string'
                  OR tool.value #>> '{}' <> ALL ($6::text[])
           )
    ) THEN 'nested_agent_invalid'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_message_group AS pending ON pending.conversation_id = c.id
        WHERE pending.is_streaming
          AND NOT EXISTS (
              SELECT 1 FROM chat_message_group AS newer
              WHERE newer.conversation_id = pending.conversation_id
                AND newer.reply_to_id IS NOT NULL
                AND (newer.created_at > pending.created_at
                     OR (newer.created_at = pending.created_at AND newer.seq > pending.seq))
          )
          AND NOT EXISTS (
              SELECT 1 FROM chat_message_group AS retried
              WHERE retried.id = pending.reply_to_id AND retried.id = $5::uuid
          )
    ) THEN 'answer_in_progress'
    WHEN EXISTS (
        SELECT 1
        FROM conversation AS c
        JOIN chat_message_group AS g ON g.conversation_id = c.id
        JOIN chat_message_items AS i ON i.message_group_id = g.id
        WHERE i.item_type = 'context_message'
          AND NOT EXISTS (
              SELECT 1
              FROM chat_messages_context AS ctx
              WHERE ctx.id = i.id
                AND ctx.context_type = 'support_assistant_context'
                AND jsonb_typeof(ctx.context_data) = 'object'
                AND ctx.context_data ->> 'user_id' = $2::uuid::text
                AND ctx.context_data ->> 'project_id' = ($4::uuid)::text
                AND ctx.context_data - 'user_id' - 'project_id' = '{}'::jsonb
          )
    ) THEN 'context_message'
    ELSE 'unknown'
END, ` + invalidToolkitNamesSQL

const diagnoseCurrentRegenerationSQL = `
WITH response AS (
    SELECT g.id, g.conversation_id, g.reply_to_id, g.author_participant_id
    FROM chat_message_group AS g
    WHERE g.id = $1::uuid
)
SELECT CASE
    WHEN NOT EXISTS (SELECT 1 FROM response)
        OR NOT EXISTS (
            SELECT 1
            FROM response AS r
            JOIN chat_participant_mapping AS am ON am.conversation_id = r.conversation_id
            JOIN chat_participants AS ap
              ON ap.id = am.participant_id AND ap.entity_name = 'user'
             AND ap.entity_meta ->> 'id' = $2::uuid::text
        ) THEN 'response_missing'
    WHEN NOT EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_conversations AS c ON c.id = r.conversation_id
        JOIN chat_message_group AS q ON q.id = r.reply_to_id AND q.conversation_id = c.id
    ) THEN 'question_missing'
    WHEN NOT EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_participants AS rp ON rp.id = r.author_participant_id
        WHERE rp.entity_name IN ('application', 'dummy')
    ) THEN 'participant_not_agent'
    WHEN NOT EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_message_group AS q ON q.id = r.reply_to_id
        JOIN chat_participants AS qp ON qp.id = q.author_participant_id AND qp.entity_name = 'user'
        JOIN chat_message_items AS i ON i.message_group_id = q.id AND i.item_type = 'text_message'
        JOIN chat_messages_text AS t ON t.id = i.id
    ) THEN 'question_missing'
    WHEN NOT EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_conversations AS c ON c.id = r.conversation_id
        JOIN chat_message_group AS q ON q.id = r.reply_to_id
        JOIN chat_participants AS qp ON qp.id = q.author_participant_id
        WHERE c.author_id = $2::uuid
           OR qp.entity_meta ->> 'id' = $2::uuid::text
    ) THEN 'regeneration_actor_mismatch'
    WHEN EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_participants AS rp ON rp.id = r.author_participant_id
        WHERE rp.entity_name = 'application'
          AND (
              CASE WHEN COALESCE(rp.entity_meta ->> 'project_id', '') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                   THEN (rp.entity_meta ->> 'project_id')::uuid
              END
          ) IS DISTINCT FROM $3::uuid
    ) THEN 'foreign_project'
    WHEN EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_message_items AS qi ON qi.message_group_id = r.reply_to_id
        WHERE qi.item_type NOT IN ('text_message', 'context_message', 'attachment_message')
    ) OR EXISTS (
        SELECT 1
        FROM response AS r
        JOIN chat_message_items AS ri ON ri.message_group_id = r.id
        WHERE ri.item_type NOT IN ('text_message', 'canvas_message')
    ) THEN 'regeneration_unsupported_items'
    ELSE 'unknown'
END
`

func diagnoseAdhocNoRow(
	ctx context.Context,
	tx sqlExecutor,
	conversationUUID pgtype.UUID,
	actorUserID objectids.UserID,
	targetParticipantID objectids.ParticipantID,
	projectID objectids.ProjectID,
	questionID pgtype.UUID,
) error {
	return runDiagnosisSavepoint(ctx, tx, func() (string, []string, error) {
		var code string
		var toolkits []string
		err := tx.QueryRow(
			ctx, diagnoseCurrentAdhocTurnSQL,
			conversationUUID, actorUserID, targetParticipantID,
			projectID, questionID, authorableInternalToolNames(),
		).Scan(&code, &toolkits)
		return code, toolkits, err
	})
}

func diagnoseRegenerationNoRow(
	ctx context.Context,
	tx sqlExecutor,
	responseMessageID pgtype.UUID,
	actorUserID objectids.UserID,
	projectID objectids.ProjectID,
) error {
	return runDiagnosisSavepoint(ctx, tx, func() (string, []string, error) {
		var code string
		err := tx.QueryRow(
			ctx, diagnoseCurrentRegenerationSQL,
			responseMessageID, actorUserID, projectID,
		).Scan(&code)
		return code, nil, err
	})
}

func runDiagnosisSavepoint(
	ctx context.Context,
	tx sqlExecutor,
	query func() (string, []string, error),
) error {
	const savepoint = "agent_start_diagnose"
	if _, err := tx.Exec(ctx, "SAVEPOINT "+savepoint); err != nil {
		slog.WarnContext(ctx, "agent start: refusal diagnosis failed", "err", err)
		return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalNoTurnRow)
	}
	code, toolkits, err := query()
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		if _, rollbackErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+savepoint); rollbackErr != nil {
			slog.WarnContext(ctx, "agent start: diagnosis savepoint rollback failed", "err", rollbackErr)
		}
		slog.WarnContext(ctx, "agent start: refusal diagnosis failed", "err", err)
		return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalNoTurnRow)
	}
	if _, releaseErr := tx.Exec(ctx, "RELEASE SAVEPOINT "+savepoint); releaseErr != nil {
		slog.WarnContext(ctx, "agent start: refusal diagnosis failed", "err", releaseErr)
		return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalNoTurnRow)
	}
	refusal := agentexecutionapp.StartRefusal(code)
	if refusal == agentexecutionapp.RefusalToolkitInvalid {
		return agentexecutionapp.UnsupportedStartRefusedForToolkits(toolkits)
	}
	if agentexecutionapp.StartRefusalSentence(refusal) != "" {
		return agentexecutionapp.UnsupportedStartRefused(refusal)
	}
	return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalNoTurnRow)
}

// authorableInternalToolNames is the resolver's allowlist, sorted, as the
// diagnosis parameter.
func authorableInternalToolNames() []string {
	names := make([]string, 0, len(currentAuthorableInternalTools))
	for name := range currentAuthorableInternalTools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
