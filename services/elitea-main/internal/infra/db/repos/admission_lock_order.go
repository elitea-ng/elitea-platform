package repos

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// existingAnswer is the answer that the admitted turn writes on: a regenerate,
// a continuation and a fan-out wake name one. A new question names none.
func existingAnswer(admission agentexecutionapp.Admission) string {
	switch {
	case admission.CurrentRegenerateTurn != nil:
		return admission.CurrentRegenerateTurn.ResponseMessageID
	case admission.CurrentContinueTurn != nil:
		return admission.CurrentContinueTurn.ResponseMessageID
	case admission.CurrentFanoutWakeTurn != nil:
		return admission.CurrentFanoutWakeTurn.ResponseMessageID
	}
	return ""
}

// lockEarlierAnswers locks what the admission of a turn changes on answers
// that exist: the live jobs, and then the answers, newest first. The admission
// calls it before it locks the conversation or writes a message, so that it
// has the one lock order (beginAnswerDelete):
//
//	execution job, message groups (newest first), ledger rows, conversation
//
// The admission takes the ledger rows after the conversation. That is safe,
// because every writer of an answer's ledger rows locks the answer first.
//
// answer names the answer the turn writes on. A new question passes "", and
// the answers are those of the conversation with an open card, which the
// question supersedes (supersedeEarlierTurnInterrupts), and the answers that
// stream under an automatic continuation, which a person's question stops
// (supersedeAutomaticContinuations, #4048).
//
// It decides nothing. The checks of the admission run after the conversation
// lock and read the rows again.
func lockEarlierAnswers(ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, conversationUUID, answer string) error {
	earlier := `response.uuid = $2::uuid AND $3::uuid IS NOT NULL`
	if answer == "" {
		// Driven by the open-card index (project_id, conversation_id).
		earlier = `$2::text = '' AND (response.uuid IN (
    SELECT card.root_response_id FROM elitea_runtime.execution_interrupts AS card
    WHERE card.project_id = $3 AND card.conversation_id = conversation.id AND card.state IN ('PENDING', 'DECIDED'))
    OR (` + streamingContinuationLock + `))`
	}
	if _, err := tx.Exec(ctx, `
SELECT job.execution_id
FROM chat_message_group AS response
JOIN chat_conversations AS conversation ON conversation.id = response.conversation_id
JOIN elitea_runtime.execution_jobs AS job
  ON job.execution_id = response.task_id AND job.projection_project_id = $3
WHERE conversation.id = $1::uuid AND job.state IN `+nonTerminalJobStates+` AND `+earlier+`
ORDER BY job.execution_id
FOR NO KEY UPDATE OF job`, conversationUUID, answer, projectID); err != nil {
		return fmt.Errorf("lock the runs of earlier answers: %w", err)
	}
	if _, err := tx.Exec(ctx, `
SELECT response.id
FROM chat_message_group AS response
JOIN chat_conversations AS conversation ON conversation.id = response.conversation_id
WHERE conversation.id = $1::uuid AND `+earlier+`
ORDER BY response.id DESC
FOR UPDATE OF response`, conversationUUID, answer, projectID); err != nil {
		return fmt.Errorf("lock earlier answers: %w", err)
	}
	return nil
}
