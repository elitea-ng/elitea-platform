package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	interruptdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// A person's message wins over an automatic continuation (#4048).
//
// A continuation that Main starts by itself (a goal check that is not met, a
// step limit, an output limit: a link of an unattended chain after the first)
// writes an answer the person did not ask for. While it streams, the overlap
// gate of a new turn refused the person's next message with "the previous
// answer ... is still being written", although the person saw a finished
// answer and had no way to stop what they did not start. Now the message
// stops the continuation, in the transaction that admits the message:
//
//   - the run is asked to stop, a node recovery and the tool calls in flight
//     are cancelled, and the answer is settled as Stop settles it: what it
//     wrote stays, an empty one goes with its synthetic question;
//   - the chain ends as cancelled, so no later link starts next to the
//     message. A chain whose run settled and waits for its goal check ends
//     the same way, so a queued continuation never starts.
//
// A streaming answer that a person asked for (a link 0, a chat message) is
// not touched: the gate refuses as before. So is a run that is paused: its
// cards are superseded by the new question (supersedeEarlierTurnInterrupts).
//
// Lock order is that of beginAnswerDelete and lockEarlierAnswers: the runs'
// jobs, the answers newest first, the conversation. lockEarlierAnswers locks
// a streaming continuation with them.

// streamingContinuationLock selects, in lockEarlierAnswers, the answers that
// stream under a run that is a continuation of a chain.
const streamingContinuationLock = `response.is_streaming AND EXISTS (
    SELECT 1 FROM elitea_runtime.run_chain_links AS link
    WHERE link.execution_id = response.task_id AND link.continuation_index > 0)`

// continuationAnswer is a streaming answer that blocks a new turn.
type continuationAnswer struct {
	responseID     objectids.MessageID
	responseUUID   string
	questionID     *objectids.MessageID
	conversationID objectids.ConversationID
	executionID    string
	generation     int64
	clientGen      string
	root           string
	automatic      bool
}

// personsNewQuestion reports whether an admission is a person's new message:
// not a continuation of Main, not a turn of the floor engine, not a run that
// a schedule, a webhook or a heartbeat started.
func personsNewQuestion(admission agentexecutionapp.Admission) bool {
	if admission.CurrentTurn == nil && admission.CurrentAdhocTurn == nil {
		return false
	}
	if admission.Unattended != nil && admission.Unattended.Continue != nil {
		return false
	}
	if admission.Floor != nil && admission.Floor.StartTurnQuestionID != "" {
		return false
	}
	return !admission.Record.Job.TriggerOrigin.Automated()
}

// supersedeAutomaticContinuations stops the streaming automatic continuation
// that blocks a person's new turn, and ends the open chains of the
// conversation. It answers true when it stopped a run. It stops nothing, and
// answers false, when any streaming answer that blocks the turn is not an
// automatic continuation: the gate then refuses as before. The caller holds
// the locks of lockEarlierAnswers.
func supersedeAutomaticContinuations(
	ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, conversationUUID string, actorUserID objectids.UserID,
) (bool, []resolvedNotice, error) {
	rows, err := tx.Query(ctx, `
SELECT response.id, response.id::text, response.reply_to_id, response.conversation_id,
       COALESCE(response.task_id, ''), COALESCE(response.meta ->> 'execution_generation', ''),
       COALESCE(job.generation, 0), COALESCE(link.root_execution_id, ''),
       COALESCE(link.continuation_index > 0, FALSE) AND job.execution_id IS NOT NULL
FROM chat_message_group AS response
JOIN chat_conversations AS conversation ON conversation.id = response.conversation_id
LEFT JOIN elitea_runtime.run_chain_links AS link ON link.execution_id = response.task_id
LEFT JOIN elitea_runtime.agent_execution_jobs AS binding
  ON binding.execution_id = response.task_id AND binding.client_message_id = response.id::text
 AND binding.client_execution_generation = response.meta ->> 'execution_generation'
LEFT JOIN elitea_runtime.execution_jobs AS job
  ON job.execution_id = binding.execution_id AND job.generation = binding.generation
 AND job.capability_id = binding.capability_id
WHERE conversation.id = $1::uuid AND response.is_streaming
  AND NOT EXISTS (
      SELECT 1 FROM chat_message_group AS newer
      WHERE newer.conversation_id = response.conversation_id AND newer.reply_to_id IS NOT NULL
        AND (newer.created_at > response.created_at
             OR (newer.created_at = response.created_at AND newer.seq > response.seq)))
ORDER BY response.seq DESC`, conversationUUID)
	if err != nil {
		return false, nil, fmt.Errorf("read the streaming answers: %w", err)
	}
	blockers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (continuationAnswer, error) {
		var a continuationAnswer
		err := row.Scan(&a.responseID, &a.responseUUID, &a.questionID, &a.conversationID, &a.executionID,
			&a.clientGen, &a.generation, &a.root, &a.automatic)
		return a, err
	})
	if err != nil {
		return false, nil, fmt.Errorf("read the streaming answers: %w", err)
	}
	if len(blockers) == 0 {
		return false, nil, nil
	}
	for _, blocker := range blockers {
		if !blocker.automatic {
			return false, nil, nil
		}
	}
	executor := pgxExecutor{queryer: tx}
	queries := sqlcgen.New(tx)
	var notices []resolvedNotice
	for _, blocker := range blockers {
		tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_jobs AS job
SET desired_state = 'CANCELLED'
WHERE job.execution_id = $1 AND job.generation = $2
  AND job.desired_state IN ('RUNNING', 'SUSPENDED')
  AND job.state IN `+nonTerminalJobStates, blocker.executionID, blocker.generation)
		if err != nil {
			return false, nil, fmt.Errorf("stop the continuation: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// The run ended on its own and its terminal frame settles the
			// answer: there is nothing to stop, and nothing to project.
			continue
		}
		if err := cancelNodeRecovery(ctx, executor, blocker.executionID, uint64(blocker.generation)); err != nil {
			return false, nil, err
		}
		if err := cancelCodeToolkitChildren(ctx, executor, blocker.executionID, blocker.generation); err != nil {
			return false, nil, err
		}
		if blocker.questionID == nil {
			return false, nil, errors.New("the continuation's answer has no question")
		}
		held := stopKeepsHeldTurn(ctx, executor, projectID, blocker.conversationID, blocker.executionID)
		projection, err := queries.ProjectCurrentAgentStop(ctx, sqlcgen.ProjectCurrentAgentStopParams{
			ResponseMessageGroupID: objectids.PG(blocker.responseID),
			QuestionMessageGroupID: objectids.PG(*blocker.questionID),
			ExecutionID:            blocker.executionID,
			ExecutionGeneration:    blocker.clientGen,
			KeepHeld:               held,
		})
		if err != nil {
			return false, nil, fmt.Errorf("settle the stopped continuation: %w", err)
		}
		_, notice, err := closeOpenExecutionInterrupts(ctx, executor, blocker.responseUUID,
			interruptdomain.StateSuperseded, interruptdomain.Closer{ActorUserID: actorUserID})
		if err != nil {
			return false, nil, fmt.Errorf("supersede the cards of the stopped continuation: %w", err)
		}
		notices = append(notices, notice)
		if err := closeApprovalPauses(ctx, executor, blocker.responseUUID, ApprovalOutcomeSuperseded,
			actorUserID, ""); err != nil {
			return false, nil, err
		}
		if projection.Deleted {
			if err := DiscardTurnSteering(ctx, executor, projectID, blocker.conversationID, blocker.responseUUID); err != nil {
				return false, nil, err
			}
		}
		if _, err := endRunChain(ctx, tx, blocker.root, unattended.EndCancelled, ""); err != nil {
			return false, nil, err
		}
	}
	return len(notices) > 0, notices, nil
}

// endOpenChainsOfConversation ends the open chains of a conversation whose
// run has settled and waits for its goal check or its next link: the person's
// message ends them as cancelled, so a continuation that was queued does not
// start next to it. A chain whose last run streams, or waits parked on a
// card or on an external condition, is not touched here: the first is refused
// by the gate, the others end with their card or resume on their own.
func endOpenChainsOfConversation(ctx context.Context, tx pgx.Tx, conversationUUID string) error {
	rows, err := tx.Query(ctx, `
SELECT chain.root_execution_id
FROM elitea_runtime.run_chains AS chain
WHERE chain.conversation_uuid = $1::uuid AND chain.end_state IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM elitea_runtime.external_waits AS wait
      WHERE wait.chain_root_execution_id = chain.root_execution_id AND wait.state IN ('WAITING', 'DECIDED'))
  AND NOT EXISTS (
      SELECT 1 FROM chat_message_group AS parked
      WHERE parked.task_id = chain.last_execution_id AND parked.meta ? 'fanout_parked_v1')
ORDER BY chain.root_execution_id`, conversationUUID)
	if err != nil {
		return fmt.Errorf("read the open chains: %w", err)
	}
	roots, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the open chains: %w", err)
	}
	for _, root := range roots {
		if _, err := endRunChain(ctx, tx, root, unattended.EndCancelled, ""); err != nil {
			return err
		}
	}
	return nil
}

// stopAutomaticContinuation is the start path's half of the rule: the resolve
// of a person's new turn found a streaming answer, so it stops the automatic
// continuation in a transaction of its own, with the locks and the order of
// the admission, and answers true when it stopped one. The admission repeats
// the stop in its own transaction, which is the one that decides; this one
// only lets the person's message past the resolve. The live notices of cards it
// closes are left to the reload. A message that the
// admission then refuses has stopped the continuation all the same.
func (repository *CurrentAgentStartRepository) stopAutomaticContinuation(
	ctx context.Context, projectID objectids.ProjectID, conversationUUID string, actorUserID objectids.UserID,
) (bool, error) {
	var stopped bool
	err := repository.projects.WithinProjectTx(ctx, projectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(executor sqlExecutor) error {
			wrapped, ok := executor.(pgxExecutor)
			if !ok {
				return errors.New("the continuation stop needs a transaction")
			}
			tx, ok := wrapped.queryer.(pgx.Tx)
			if !ok {
				return errors.New("the continuation stop needs a transaction")
			}
			if err := lockEarlierAnswers(ctx, executor, projectID, conversationUUID, ""); err != nil {
				return err
			}
			var err error
			stopped, _, err = supersedeAutomaticContinuations(ctx, tx, projectID, conversationUUID, actorUserID)
			if err != nil || !stopped {
				return err
			}
			return endOpenChainsOfConversation(ctx, tx, conversationUUID)
		})
	if err != nil {
		return false, err
	}
	return stopped, nil
}
