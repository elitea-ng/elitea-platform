package repos

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Dataset cases that come from a file (issue 4138) or from a chat turn or a
// run (issue 4139). They share the lock, the cap and the insert of AddCase.

// evalRunSources are the conversations that are RUNS of an agent: its editor
// Test, an MCP call, a trigger or schedule, and a heartbeat. The mcp and
// trigger values are the constants of internal/api/v2/mcp and
// internal/api/v2/pipelinetriggers, which import this package.
//
// An evaluation's own case runs (EvalConversationSource) are in neither list:
// their questions are dataset cases already.
var evalRunSources = []string{
	conversations.EditorTestSource, "mcp", "pipeline_trigger", HeartbeatConversationSource,
}

// evalNoCaseSources are the conversations that are neither a chat nor a run of
// the agent as the dialog means it. Local work stays out because its turns
// quote a folder on a person's computer.
var evalNoCaseSources = []string{
	EvalConversationSource, conversations.LocalWorkSource, "local_child", conversations.ToolkitsSource,
	"toolkit", "support", "deepwiki", "inventory",
}

// ImportCases appends every case with the source `import`, or none. The room
// is counted under the dataset's lock, so two imports cannot both take it.
func (r *EvalDatasetsRepo) ImportCases(
	ctx context.Context, projectID, datasetID string, cases []evaluation.CaseWriteInput,
) ([]evaluation.DatasetCase, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	id, err := parseEvalID(datasetID, "dataset")
	if err != nil {
		return nil, err
	}
	stored := make([]evaluation.DatasetCase, 0, len(cases))
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := lockEvalDataset(ctx, tx, schema, id); err != nil {
			return err
		}
		var held int
		if err := tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT count(*)::int FROM %s.eval_dataset_cases WHERE dataset_id = $1`, schema), id).Scan(&held); err != nil {
			return fmt.Errorf("eval datasets: import: count cases: %w", err)
		}
		if held+len(cases) > evaluation.MaxCasesPerDataset {
			return apierr.Conflict(fmt.Sprintf(
				"the file has %d cases and this dataset has room for %d: it holds %d of at most %d, excluded cases included. No case was imported",
				len(cases), max(evaluation.MaxCasesPerDataset-held, 0), held, evaluation.MaxCasesPerDataset))
		}
		for _, input := range cases {
			row, err := insertEvalCase(ctx, tx, schema, id, input, evaluation.CaseSourceImport)
			if err != nil {
				return err
			}
			stored = append(stored, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// evalTurnFrom joins an agent's answer to its question, both people and the
// conversation. %[1]s is the tenant schema.
const evalTurnFrom = `
	FROM %[1]s.chat_message_group AS answer
	JOIN %[1]s.chat_participants AS agent
	  ON agent.id = answer.author_participant_id AND agent.entity_name = 'application'
	JOIN %[1]s.chat_message_group AS question
	  ON question.id = answer.reply_to_id AND question.conversation_id = answer.conversation_id
	JOIN %[1]s.chat_participants AS asker
	  ON asker.id = question.author_participant_id AND asker.entity_name = 'user'
	JOIN %[1]s.chat_conversations AS c ON c.id = answer.conversation_id`

// evalTurnUsable admits a FINISHED answer with text on both sides: not
// streaming, not an error, not paused for a person, not cut off at the output
// limit, and not a side message.
const evalTurnUsable = `
	NOT answer.is_streaming
	AND COALESCE(answer.meta ->> 'is_error', 'false') <> 'true'
	AND NOT (answer.meta ? 'hitl_interrupt' OR answer.meta ? 'hitl_interrupts' OR answer.meta ? 'authorization_requests')
	AND COALESCE(answer.meta -> 'output_limit_reached' <> 'true'::jsonb, TRUE)
	AND answer.visibility = 'all' AND question.visibility = 'all'`

// evalTurnText is the text of one message group, joined as the transcript
// joins it (messageSelectSQL).
func evalTurnText(schema, group string) string {
	return fmt.Sprintf(`COALESCE((
		SELECT string_agg(text.content,
			CASE WHEN COALESCE(%[2]s.meta ->> 'output_limit_sequence', '') ~ '^[1-9][0-9]*$' THEN '' ELSE E'\n' END
			ORDER BY item.order_index, item.id)
		FROM %[1]s.chat_message_items AS item
		JOIN %[1]s.chat_messages_text AS text ON text.id = item.id
		WHERE item.message_group_id = %[2]s.id AND item.item_type = 'text_message'), '')`, schema, group)
}

// evalTurnHasText is the cheap form of "the text is not blank".
func evalTurnHasText(schema, group, condition string) string {
	return fmt.Sprintf(`EXISTS (
		SELECT 1 FROM %[1]s.chat_message_items AS item
		JOIN %[1]s.chat_messages_text AS text ON text.id = item.id
		WHERE item.message_group_id = %[2]s.id AND item.item_type = 'text_message' AND %[3]s)`, schema, group, condition)
}

const (
	evalNotBlank = `btrim(text.content, E' \t\r\n') <> ''`
	// Hidden conversations stay out of both lists, as they stay out of the
	// chat list. The one exception is the editor Test, which is always hidden
	// and is the run a person makes most.
	evalNotHidden = `COALESCE(c.meta ->> 'is_hidden', '') <> 'true'`
)

// evalConversationKind is the condition of one tab. The arguments are the
// placeholders of evalRunSources and evalNoCaseSources.
func evalConversationKind(kind string, runs, none int) string {
	if kind == evaluation.CaseTurnKindRuns {
		return fmt.Sprintf(`(c.source = ANY($%d::text[]) AND (c.source = '%s' OR %s) AND NOT COALESCE(c.source = ANY($%d::text[]), FALSE))`,
			runs, conversations.EditorTestSource, evalNotHidden, none)
	}
	return fmt.Sprintf(`(NOT COALESCE(c.source = ANY($%d::text[]), FALSE) AND NOT COALESCE(c.source = ANY($%d::text[]), FALSE) AND %s)`,
		runs, none, evalNotHidden)
}

// evalAgentIs matches an agent participant to an agent of THIS project. A
// published agent of another project can have the same numeric id. A
// participant stored without a project is this project's.
func evalAgentIs(project objectids.ProjectID) string {
	return fmt.Sprintf(`COALESCE(NULLIF(agent.entity_meta ->> 'project_id', ''), $%[1]d::text) = $%[1]d::text`, project)
}

// ListCaseTurns lists one agent's turns, newest first, that the actor in ctx
// may read. The rule is chatauthority's DETAIL rule, the one the transcript
// itself applies, and not the listing rule: a project administrator may see
// that a private chat exists, and may not read it.
func (r *EvalDatasetsRepo) ListCaseTurns(
	ctx context.Context, projectID string, filter evaluation.CaseTurnFilter,
) (evaluation.CaseTurnPage, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return evaluation.CaseTurnPage{}, err
	}
	access, err := chatauthority.Load(ctx, r.pool, projectID)
	if err != nil {
		return evaluation.CaseTurnPage{}, err
	}
	args := []any{projectID, filter.ApplicationID.String(), evalRunSources, evalNoCaseSources, filter.Limit + 1, filter.Offset}
	visible, visibleArgs := access.Predicate(schema, "c", len(args)+1, chatauthority.Detail)
	args = append(args, visibleArgs...)
	where := []string{
		evalAgentIs(objectids.ProjectIDFromTestNumber(1)), `agent.entity_meta ->> 'id' = $2`, evalConversationKind(filter.Kind, 3, 4), visible, evalTurnUsable,
		evalTurnHasText(schema, "question", evalNotBlank), evalTurnHasText(schema, "answer", evalNotBlank),
	}
	if filter.Query != "" {
		args = append(args, "%"+escapeLike(filter.Query)+"%")
		like := fmt.Sprintf(`ILIKE $%d ESCAPE '\'`, len(args))
		where = append(where, "(c.name "+like+" OR "+
			evalTurnHasText(schema, "question", "text.content "+like)+" OR "+
			evalTurnHasText(schema, "answer", "text.content "+like)+")")
	}

	// The page is chosen first, and only its rows have their text read.
	query := fmt.Sprintf(`
		WITH page AS (
			SELECT answer.id AS answer_id, question.id AS question_id, c.id AS conversation_id`+evalTurnFrom, schema) + `
			WHERE ` + strings.Join(where, " AND ") + `
			ORDER BY answer.created_at DESC, answer.id DESC
			LIMIT $5 OFFSET $6
		)
		SELECT answer.uuid::text, COALESCE(c.uuid::text, ''), COALESCE(c.name, ''), c.is_private, answer.created_at,
		       ` + evalTurnText(schema, "question") + `, ` + evalTurnText(schema, "answer") + fmt.Sprintf(`
		FROM page
		JOIN %[1]s.chat_message_group AS answer ON answer.id = page.answer_id
		JOIN %[1]s.chat_message_group AS question ON question.id = page.question_id
		JOIN %[1]s.chat_conversations AS c ON c.id = page.conversation_id
		ORDER BY answer.created_at DESC, answer.id DESC`, schema)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return evaluation.CaseTurnPage{}, fmt.Errorf("eval datasets: list turns: %w", err)
	}
	defer rows.Close()
	page := evaluation.CaseTurnPage{Rows: []evaluation.CaseTurn{}}
	for rows.Next() {
		var turn evaluation.CaseTurn
		if err := rows.Scan(&turn.MessageID, &turn.ConversationID, &turn.ConversationName, &turn.IsPrivate,
			&turn.CreatedAt, &turn.Input, &turn.ExpectedOutput); err != nil {
			return evaluation.CaseTurnPage{}, fmt.Errorf("eval datasets: scan turn: %w", err)
		}
		var cutInput, cutOutput bool
		turn.Input, cutInput = previewText(turn.Input)
		turn.ExpectedOutput, cutOutput = previewText(turn.ExpectedOutput)
		turn.Truncated = cutInput || cutOutput
		page.Rows = append(page.Rows, turn)
	}
	if err := rows.Err(); err != nil {
		return evaluation.CaseTurnPage{}, fmt.Errorf("eval datasets: list turns: %w", err)
	}
	if len(page.Rows) > filter.Limit {
		page.Rows, page.HasMore = page.Rows[:filter.Limit], true
	}
	return page, nil
}

func previewText(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > evaluation.CaseTurnPreviewRunes {
		return string(runes[:evaluation.CaseTurnPreviewRunes]), true
	}
	return text, false
}

// AddCaseFromTurn stores one turn as a case. The turn is read HERE, under the
// actor's own access and in the transaction that writes the case. A turn that
// does not exist, that the actor may not read, that is not finished, or that
// is another agent's answers the same 404, so the refusal tells nobody that a
// private chat exists.
func (r *EvalDatasetsRepo) AddCaseFromTurn(
	ctx context.Context, projectID, datasetID, messageID string, copyPrivate bool,
) (evaluation.DatasetCase, error) {
	schema, err := tenantSchema(projectID)
	if err != nil {
		return evaluation.DatasetCase{}, err
	}
	id, err := parseEvalID(datasetID, "dataset")
	if err != nil {
		return evaluation.DatasetCase{}, err
	}
	access, err := chatauthority.Load(ctx, r.pool, projectID)
	if err != nil {
		return evaluation.DatasetCase{}, err
	}

	var created evaluation.DatasetCase
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		applicationID, err := lockEvalDataset(ctx, tx, schema, id)
		if err != nil {
			return err
		}
		args := []any{projectID, messageID, evalRunSources, evalNoCaseSources}
		visible, visibleArgs := access.Predicate(schema, "c", len(args)+1, chatauthority.Detail)
		args = append(args, visibleArgs...)
		where := []string{
			evalAgentIs(objectids.ProjectIDFromTestNumber(1)), `answer.uuid = $2::uuid`, visible, evalTurnUsable,
			"(" + evalConversationKind(evaluation.CaseTurnKindChats, 3, 4) + " OR " +
				evalConversationKind(evaluation.CaseTurnKindRuns, 3, 4) + ")",
		}
		if applicationID != nil {
			args = append(args, strconv.FormatInt(applicationID.Int64(), 10))
			where = append(where, fmt.Sprintf(`agent.entity_meta ->> 'id' = $%d`, len(args)))
		}
		var question, answer string
		var isPrivate bool
		err = tx.QueryRow(ctx, `SELECT c.is_private, `+evalTurnText(schema, "question")+`, `+evalTurnText(schema, "answer")+
			fmt.Sprintf(evalTurnFrom, schema)+` WHERE `+strings.Join(where, " AND "), args...).Scan(&isPrivate, &question, &answer)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("this answer is not available: it must be a finished answer of this agent in a chat or run that you can open")
		}
		if err != nil {
			return fmt.Errorf("eval datasets: read turn: %w", err)
		}
		// Asked HERE and not from the list: the chat can have been made private
		// after the caller saw it. Only a caller who may read it gets this far.
		if isPrivate && !copyPrivate {
			return apierr.BadRequest("this chat is private: everyone who can read the project's datasets will be able to read the copy. Send confirm_private_copy to copy it")
		}

		input := evaluation.CaseWriteInput{Input: question, ExpectedOutput: &answer}
		input.Normalize()
		if *input.ExpectedOutput == "" {
			return apierr.BadRequest("the agent's answer has no text")
		}
		if err := input.Validate(); err != nil {
			return err
		}
		created, err = insertEvalCase(ctx, tx, schema, id, input, evaluation.CaseSourceConversation)
		return err
	})
	if err != nil {
		return evaluation.DatasetCase{}, err
	}
	return created, nil
}
