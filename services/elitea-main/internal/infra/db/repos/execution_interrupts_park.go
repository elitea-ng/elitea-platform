package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// parkedMetadataKey is the parked terminal frame's response_metadata member
// (fanout-interrupt-decisions §8, §9).
const parkedMetadataKey = "fanout_parked_v1"

// currentAgentFanoutParked is a paused terminal frame (agent_hitl_interrupt)
// that carries fanout_parked_v1 instead of root pause cards.
type currentAgentFanoutParked struct {
	ThreadID      string
	Parked        domain.Parked
	InvokedSkills json.RawMessage
	// Settlement is set by persistCurrentAgentFanoutParked, inside the
	// terminal transaction; the caller acts on it only after commit.
	Settlement ParkSettlement
}

// errInvalidParkedTerminal refuses a parked terminal frame. It is both the
// projection's typed result refusal and the ledger's parked-payload refusal.
var errInvalidParkedTerminal = fmt.Errorf("%w: %w", outputapp.ErrAgentExecutionResultMismatch, domain.ErrInvalidParked)

// decodeCurrentAgentFanoutParked reports whether a paused terminal frame is
// a parked fan-out frame, and decodes it strictly when it is. A frame that
// carries fanout_parked_v1 together with a root pause member, or whose
// payload fails fanout-parked.schema.json, is refused: one frame is one
// pause authority, and a malformed park is never stored as a silent park.
func decodeCurrentAgentFanoutParked(contentJSON, responseMetadata json.RawMessage) (currentAgentFanoutParked, bool, error) {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(responseMetadata, &metadata) != nil {
		return currentAgentFanoutParked{}, false, outputapp.ErrAgentExecutionResultMismatch
	}
	raw, parked := metadata[parkedMetadataKey]
	if !parked {
		return currentAgentFanoutParked{}, false, nil
	}
	for _, key := range legacyPauseMembers {
		if _, mixed := metadata[key]; mixed {
			return currentAgentFanoutParked{}, true, errInvalidParkedTerminal
		}
	}
	var content, threadID string
	if json.Unmarshal(contentJSON, &content) != nil || content == "" || len(content) > 64*1024 ||
		strings.ContainsRune(content, '\x00') ||
		json.Unmarshal(metadata["thread_id"], &threadID) != nil || threadID == "" || len(threadID) > 256 ||
		strings.ContainsRune(threadID, '\x00') {
		return currentAgentFanoutParked{}, true, errInvalidParkedTerminal
	}
	payload, err := domain.ParseParked(raw)
	if err != nil {
		return currentAgentFanoutParked{}, true, errInvalidParkedTerminal
	}
	invokedSkills, err := mergeCurrentAgentInvokedSkills(nil, metadata["invoked_skills"])
	if err != nil {
		return currentAgentFanoutParked{}, true, outputapp.ErrAgentExecutionResultMismatch
	}
	return currentAgentFanoutParked{ThreadID: threadID, Parked: payload, InvokedSkills: invokedSkills}, true, nil
}

// persistCurrentAgentFanoutParked records the parked response and settles
// the park in the terminal transaction, under the response row lock the
// caller already holds (LockCurrentAgentResponseForTerminal), so it
// serializes with Decide (contract §8). Every pending entry must be a card of
// this response that is open (PENDING or DECIDED), or that a new turn closed
// while the run was live: the worker does not know about that. The response
// row keeps the canonical payload of the open cards for Web to reconcile
// from. With no open card left on the response, the run ends
// (endSupersededPark).
func persistCurrentAgentFanoutParked(ctx context.Context, tx sqlExecutor, expected outputapp.ExpectedAgentExecution, messageGroupID int64, existingSkills string, terminal currentAgentTerminal) error {
	parked := terminal.FanoutParked
	projectID, err := parseProjectID(expected.ProjectionProjectID)
	if err != nil || expected.Generation == 0 || expected.Generation > math.MaxInt64 {
		return outputapp.ErrAgentExecutionResultMismatch
	}
	skills, err := mergeCurrentAgentInvokedSkills([]byte(existingSkills), parked.InvokedSkills)
	if err != nil {
		return outputapp.ErrAgentExecutionResultMismatch
	}
	open, err := openParkCards(ctx, tx, objectids.ProjectIDFromInt64(projectID), expected.ClientMessageID, parked.Parked)
	if err != nil {
		return err
	}
	if len(open) == 0 {
		return endSupersededPark(ctx, tx, messageGroupID, expected, terminal, skills)
	}
	if !slices.Equal(open, parked.Parked.Pending) {
		if parked.Parked, err = parked.Parked.WaitingOn(open); err != nil {
			return errInvalidParkedTerminal
		}
	}
	tag, err := tx.Exec(ctx, `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = (meta - 'hitl_interrupt' - 'hitl_interrupts' - 'authorization_requests')
        || jsonb_build_object(
            'thread_id', $2::text,
            'fanout_parked_v1', $3::jsonb,
            'is_error', FALSE,
            'error', '',
            'invoked_skills', $4::jsonb)
        || CASE WHEN jsonb_typeof($5::jsonb) = 'object'
            THEN jsonb_build_object('skipped_capabilities', $5::jsonb)
            ELSE '{}'::jsonb END,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
WHERE id = $1`, messageGroupID, parked.ThreadID, string(parked.Parked.Canonical), string(skills),
		string(cloneJSONOrDefault(terminal.SkippedCapabilities, []byte("null"))))
	if err != nil {
		return fmt.Errorf("persist current agent fan-out park: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("persist current agent fan-out park: response row is unavailable")
	}
	settlement, err := settleParkedResponse(ctx, tx, objectids.ProjectIDFromInt64(projectID), expected.ClientMessageID, expected.ExecutionID,
		int64(expected.Generation), parked.Parked.DecisionRevisionSeen)
	switch {
	case err == nil:
		parked.Settlement = settlement
		return nil
	case errors.Is(err, domain.ErrLedgerFault), errors.Is(err, domain.ErrInvalidRaise):
		// A park the ledger cannot have produced: a revision the Worker
		// cannot have seen, or an execution outside the ledger's identity.
		return errInvalidParkedTerminal
	default:
		return err
	}
}

// parkSupersededMessage is the sentence a person sees on an answer whose run
// parked only on cards that a new turn had closed.
const parkSupersededMessage = "This answer stopped. It waited for a decision, and a new message in the conversation closed the request."

// openParkCards checks the pending cards of a park and returns the cards that
// the response still waits on. A pending card can also be one that a new turn
// closed. A card that is unknown, that another state or another writer closed
// (an acknowledgement has a claim and no actor), or that has another id,
// refuses the frame.
//
// When a new turn closed every card the frame names, the open cards are those
// of the ledger: the response can have one that the frame does not name, or a
// decision that the worker did not see. An empty result means that the
// response has no open card.
func openParkCards(ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, responseID string, parked domain.Parked) ([]domain.ParkedCard, error) {
	keys := make([]string, 0, len(parked.Pending))
	ids := make([]string, 0, len(parked.Pending))
	for _, card := range parked.Pending {
		keys, ids = append(keys, card.InterruptKey), append(ids, card.InterruptID)
	}
	var matched int
	var superseded []string
	if err := tx.QueryRow(ctx, `
SELECT count(*), COALESCE(array_agg(card.interrupt_key) FILTER (WHERE card.state = 'SUPERSEDED'), '{}')
FROM elitea_runtime.execution_interrupts card
JOIN unnest($3::text[], $4::text[]) AS pending(interrupt_key, interrupt_id)
  ON card.interrupt_key = pending.interrupt_key AND card.interrupt_id = pending.interrupt_id
WHERE card.root_response_id = $1::uuid AND card.project_id = $2
  AND (card.state IN ('PENDING', 'DECIDED')
       OR (card.state = 'SUPERSEDED' AND EXISTS (
           SELECT 1 FROM elitea_runtime.execution_interrupt_audit AS audit
           WHERE audit.root_response_id = card.root_response_id AND audit.interrupt_key = card.interrupt_key
             AND audit.transition = 'SUPERSEDED' AND audit.actor_id IS NOT NULL)))`,
		responseID, projectID, keys, ids).Scan(&matched, &superseded); err != nil {
		return nil, fmt.Errorf("check parked interrupt cards: %w", err)
	}
	if matched != len(keys) {
		return nil, errInvalidParkedTerminal
	}
	open := make([]domain.ParkedCard, 0, len(parked.Pending))
	for _, card := range parked.Pending {
		if !slices.Contains(superseded, card.InterruptKey) {
			open = append(open, card)
		}
	}
	if len(open) > 0 {
		return open, nil
	}
	// The row that a raise and a decision lock, so the list stays true.
	var revision int64
	if err := tx.QueryRow(ctx, `
SELECT decision_revision FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND project_id = $2 FOR UPDATE`, responseID, projectID).Scan(&revision); err != nil {
		return nil, fmt.Errorf("lock the parked response: %w", err)
	}
	if parked.DecisionRevisionSeen > revision {
		return nil, errInvalidParkedTerminal
	}
	rows, err := tx.Query(ctx, `
SELECT interrupt_key, interrupt_id FROM elitea_runtime.execution_interrupts
WHERE root_response_id = $1::uuid AND project_id = $2 AND state IN ('PENDING', 'DECIDED')
ORDER BY interrupt_key`, responseID, projectID)
	if err != nil {
		return nil, fmt.Errorf("read the open interrupt cards: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var card domain.ParkedCard
		if err := rows.Scan(&card.InterruptKey, &card.InterruptID); err != nil {
			return nil, fmt.Errorf("read the open interrupt cards: %w", err)
		}
		open = append(open, card)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the open interrupt cards: %w", err)
	}
	return open, nil
}

// endSupersededPark ends a run that parked only on cards a new turn closed.
// Nothing can continue it, so it records no park and queues no wake. The
// answer says why it stopped. The readers of a finished run read it as
// cancelled (responseFacts.Cancelled): it did not fail and is not done.
func endSupersededPark(ctx context.Context, tx sqlExecutor, messageGroupID int64, expected outputapp.ExpectedAgentExecution, terminal currentAgentTerminal, skills []byte) error {
	tag, err := tx.Exec(ctx, `
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = (meta - 'hitl_interrupt' - 'hitl_interrupts' - 'authorization_requests' - 'fanout_parked_v1')
        || jsonb_build_object(
            'thread_id', $2::text,
            'is_error', TRUE,
            'error', $3::text,
            'error_code', 'CANCELLED',
            'invoked_skills', $4::jsonb)
        || CASE WHEN jsonb_typeof($5::jsonb) = 'object'
            THEN jsonb_build_object('skipped_capabilities', $5::jsonb)
            ELSE '{}'::jsonb END,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
WHERE id = $1`, messageGroupID, terminal.FanoutParked.ThreadID, parkSupersededMessage, string(skills),
		string(cloneJSONOrDefault(terminal.SkippedCapabilities, []byte("null"))))
	if err != nil {
		return fmt.Errorf("end the superseded fan-out park: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("end the superseded fan-out park: response row is unavailable")
	}
	// The wake this run answered is over (settleParkedResponse).
	if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.execution_interrupt_wakes
SET state = 'DONE', updated_at = clock_timestamp()
WHERE root_response_id = $1::uuid AND state = 'ADMITTED' AND wake_execution_id = $2`,
		expected.ClientMessageID, expected.ExecutionID); err != nil {
		return fmt.Errorf("end the superseded fan-out park: %w", err)
	}
	return nil
}
