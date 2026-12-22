package agentexecution

import (
	"encoding/json"
	"errors"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/noderecovery"
)

// A condition_resume continuation (ADR-0045 Amendment 1, A1.1): the run that
// paused on wait_for_ci resumes in the same conversation, thread and response
// when Main decides its condition card (the condition held, the wait timed
// out, or a person chose Continue now). It is built the way a HITL
// continuation is: hitl_resume with the card's one decision (action
// continue, the tool result as its value). A browser never requests it: the
// request field ConditionResume is set only by ConditionResumeAdmitter.

// ConditionResumeSchema names the payload.meta.condition_resume_v1 marker.
const ConditionResumeSchema = "elitea.runtime.condition-resume.v1"

// ConditionResumeAction is the condition card's only action.
const ConditionResumeAction = "continue"

var errInvalidConditionResume = errors.New("condition resume is invalid")

// ConditionResumeIdempotencyKey is continue-condition/{response}/{wait_id}:
// the admission idempotency key of the resume job and the derived key of its
// durable wake row.
func ConditionResumeIdempotencyKey(responseMessageID, waitID string) string {
	return "continue-condition/" + responseMessageID + "/" + waitID
}

// ConditionResumeTurn is the server-owned side of one condition resume. Every
// field comes from the durable wake and wait rows.
type ConditionResumeTurn struct {
	WaitID           string
	DecisionRevision int64
	// ResumedBy is condition, timeout or person (externalwait.ResumedBy).
	ResumedBy string
	// RunCaps are the parked run's counters (A1.2), nil when it reported none.
	RunCaps *runtimev1.RunCapsCarriedV1
}

// Counted reports whether the resume raises the chain's continuations: an
// automatic resume does, a person's Continue now does not (A1.11 question 4).
func (turn ConditionResumeTurn) Counted() bool {
	return externalwait.ResumedBy(turn.ResumedBy).Counted()
}

// Validate checks the turn.
func (turn ConditionResumeTurn) Validate() error {
	switch externalwait.ResumedBy(turn.ResumedBy) {
	case externalwait.ResumedByCondition, externalwait.ResumedByTimeout, externalwait.ResumedByPerson:
	default:
		return errInvalidConditionResume
	}
	if !validUUID(turn.WaitID) || turn.DecisionRevision < 1 {
		return errInvalidConditionResume
	}
	return nil
}

// Clone copies the turn.
func (turn *ConditionResumeTurn) Clone() *ConditionResumeTurn {
	if turn == nil {
		return nil
	}
	clone := *turn
	if turn.RunCaps != nil {
		clone.RunCaps = &runtimev1.RunCapsCarriedV1{ToolCalls: turn.RunCaps.GetToolCalls(),
			ModelTurns: turn.RunCaps.GetModelTurns(), RecordsRead: turn.RunCaps.GetRecordsRead()}
	}
	return &clone
}

// validConditionDecisions accepts exactly one decision: the condition card's
// interrupt, action continue, the tool result (a JSON object) as its value.
func validConditionDecisions(decisions []CurrentHITLDecision) bool {
	if len(decisions) != 1 {
		return false
	}
	decision := decisions[0]
	if decision.Action != ConditionResumeAction || decision.GuardrailType != "" || decision.InterruptID == "" ||
		len(decision.InterruptID) > 512 || strings.ContainsRune(decision.InterruptID, '\x00') ||
		len(decision.ToolCallID) > 512 || strings.ContainsRune(decision.ToolCallID, '\x00') ||
		decision.Value == "" || len(decision.Value) > externalwait.MaxResultBytes {
		return false
	}
	var result map[string]json.RawMessage
	return json.Unmarshal([]byte(decision.Value), &result) == nil
}

// conditionResumeMeta adds the condition_resume_v1 marker to an input's meta.
func conditionResumeMeta(meta []byte, responseMessageID, waitID string) ([]byte, error) {
	if !noderecovery.ValidResponseMessageID(responseMessageID) || !validUUID(waitID) {
		return nil, errInvalidConditionResume
	}
	members := map[string]json.RawMessage{}
	if len(meta) > 0 && json.Unmarshal(meta, &members) != nil {
		return nil, errInvalidConditionResume
	}
	if members == nil {
		members = map[string]json.RawMessage{}
	}
	marker, err := json.Marshal(map[string]string{
		"schema": ConditionResumeSchema, "response_message_id": responseMessageID, "wait_id": waitID,
	})
	if err != nil {
		return nil, errInvalidConditionResume
	}
	members["condition_resume_v1"] = marker
	return json.Marshal(members)
}
