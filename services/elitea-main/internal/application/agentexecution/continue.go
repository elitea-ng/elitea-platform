package agentexecution

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

const (
	maxCurrentHITLValueBytes          = 256 * 1024
	maxCurrentHITLDecisions           = 16
	maxCurrentOutputContinuationBytes = 4 * 1024 * 1024
)

var (
	ErrCurrentAgentHITLAlreadyResolved          = errors.New("current agent HITL interrupt is already resolved")
	ErrCurrentAgentAuthorizationAlreadyResolved = errors.New("current agent authorization request is already resolved")
	ErrCurrentAgentOutputLimitAlreadyResolved   = errors.New("current agent output-limit continuation is already resolved")
	// ErrDiscoveryAnswerNotOffered: an answer for the whole chat on a call whose
	// question does not offer one (ADR-0080).
	ErrDiscoveryAnswerNotOffered = errors.New("this question has no answer for the whole chat")
	// ErrDiscoveryAnswerOfAnotherPerson: the call of a found tool belongs to the
	// turn of another person, who decides on it.
	ErrDiscoveryAnswerOfAnotherPerson = errors.New("only the person who started the turn can answer this question")
)

type CurrentContinuationKind string

const (
	CurrentContinuationHITL          CurrentContinuationKind = "hitl"
	CurrentContinuationAuthorization CurrentContinuationKind = "authorization"
	CurrentContinuationOutputLimit   CurrentContinuationKind = "output_limit"
	CurrentContinuationStatic        CurrentContinuationKind = "static"
	// CurrentContinuationFanoutWake (continue_fanout_wake.go) is Main-admitted
	// only; Validate below never accepts it from a browser request.
)

type CurrentContinuationResolveRequest struct {
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	ConversationUUID  string
	ResponseMessageID string
	Kind              CurrentContinuationKind
	AuthorizationID   string
	StaticTools       bool
}

func (request CurrentContinuationResolveRequest) Validate() error {
	if request.StaticTools && request.normalizedKind() != CurrentContinuationStatic {
		return ErrInvalidCurrentAgentStart
	}
	if !request.ProjectID.Valid() || !request.ActorUserID.Valid() ||
		!validUUID(request.ConversationUUID) || !validUUID(request.ResponseMessageID) {
		return ErrInvalidCurrentAgentStart
	}
	if request.normalizedKind() != CurrentContinuationHITL &&
		request.normalizedKind() != CurrentContinuationAuthorization &&
		request.normalizedKind() != CurrentContinuationOutputLimit && request.normalizedKind() != CurrentContinuationStatic {
		return ErrInvalidCurrentAgentStart
	}
	if request.normalizedKind() == CurrentContinuationAuthorization &&
		request.AuthorizationID != "" &&
		(len(request.AuthorizationID) > 512 || strings.ContainsRune(request.AuthorizationID, '\x00')) {
		return ErrInvalidCurrentAgentStart
	}
	if request.normalizedKind() != CurrentContinuationAuthorization && request.AuthorizationID != "" {
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func (request CurrentContinuationResolveRequest) normalizedKind() CurrentContinuationKind {
	if request.Kind == "" {
		return CurrentContinuationHITL
	}
	return request.Kind
}

// CurrentContinuationTarget is reconstructed from the paused response in the
// current project schema. Browser input never selects the graph checkpoint,
// execution generation, participant, question, or interrupt identity.
type CurrentContinuationTarget struct {
	ContinuationKind      CurrentContinuationKind
	Kind                  CurrentRegenerationKind
	TargetParticipantID   objectids.ParticipantID
	QuestionID            string
	UserInput             string
	ThreadID              string
	ExecutionGeneration   string
	InterruptID           string
	ToolCallID            string
	AvailableActions      []string
	HITLInterrupts        []CurrentHITLInterrupt
	PipelineHITLReview    *CurrentPipelineHITLReview
	PipelineStaticPause   *CurrentPipelineStaticPause
	PipelineStaticTools   *CurrentPipelineStaticTools
	AuthorizationRequests []CurrentAuthorizationRequest
	TruncatedContent      string
	OutputLimitSequence   int64
}

// CurrentPipelineHITLReview identifies a direct pipeline review from persisted state.
// Nested interrupts must not create separate chat turns.
type CurrentPipelineHITLReview struct {
	InterruptID string
	NodeName    string
	Message     string
}

func (review *CurrentPipelineHITLReview) valid() bool {
	return review != nil && validCurrentAgentText(review.InterruptID, 512) &&
		validCurrentAgentText(review.NodeName, 256) && validCurrentAgentText(review.Message, 4*1024*1024)
}

func (review *CurrentPipelineHITLReview) clone() *CurrentPipelineHITLReview {
	if review == nil {
		return nil
	}
	copy := *review
	return &copy
}

type CurrentHITLInterrupt struct {
	InterruptID      string
	AvailableActions []string
}

type CurrentAuthorizationRequest struct {
	InterruptID      string
	ToolCallID       string
	AvailableActions []string
}

type CurrentHITLDecision struct {
	InterruptID   string `json:"interrupt_id"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
	GuardrailType string `json:"guardrail_type,omitempty"`
	Action        string `json:"action"`
	Value         string `json:"value,omitempty"`
	// InThisChat keeps the answer for the rest of the conversation (ADR-0080).
	// Main keeps it in the transaction that records the decision; the worker
	// never gets it.
	InThisChat bool `json:"in_this_chat,omitempty"`
}

func (target CurrentContinuationTarget) Validate() error {
	kind := target.ContinuationKind
	if kind == "" {
		kind = CurrentContinuationHITL
	}
	if (target.Kind != CurrentRegenerationApplication && target.Kind != CurrentRegenerationAdhoc) ||
		target.TargetParticipantID.IsZero() || !validUUID(target.QuestionID) ||
		!validCurrentAgentText(target.UserInput, maxCurrentAgentUserInputBytes) ||
		target.ThreadID == "" || len(target.ThreadID) > 256 || strings.ContainsRune(target.ThreadID, '\x00') ||
		!validStoredUUID(target.ExecutionGeneration) ||
		(kind != CurrentContinuationHITL && kind != CurrentContinuationAuthorization &&
			kind != CurrentContinuationOutputLimit && kind != CurrentContinuationStatic) {
		return ErrUnsupportedCurrentAgentStart
	}
	if kind == CurrentContinuationStatic {
		return target.validateStaticContinuation()
	}
	if target.PipelineStaticPause != nil || target.PipelineStaticTools != nil {
		return ErrUnsupportedCurrentAgentStart
	}
	if review := target.PipelineHITLReview; review != nil {
		if kind != CurrentContinuationHITL || target.Kind != CurrentRegenerationApplication ||
			!review.valid() || len(target.HITLInterrupts) != 1 ||
			review.InterruptID != target.HITLInterrupts[0].InterruptID {
			return ErrUnsupportedCurrentAgentStart
		}
	}
	if kind == CurrentContinuationOutputLimit {
		if len(target.TruncatedContent) > maxCurrentOutputContinuationBytes ||
			strings.ContainsRune(target.TruncatedContent, '\x00') || target.OutputLimitSequence <= 0 ||
			len(target.HITLInterrupts) != 0 || len(target.AuthorizationRequests) != 0 ||
			target.InterruptID != "" || target.ToolCallID != "" || len(target.AvailableActions) != 0 {
			return ErrUnsupportedCurrentAgentStart
		}
		return nil
	}
	if kind == CurrentContinuationHITL {
		if len(target.HITLInterrupts) == 0 || len(target.HITLInterrupts) > maxCurrentHITLDecisions ||
			len(target.AuthorizationRequests) != 0 {
			return ErrUnsupportedCurrentAgentStart
		}
		seen := make(map[string]struct{}, len(target.HITLInterrupts))
		for _, interrupt := range target.HITLInterrupts {
			if interrupt.InterruptID == "" || len(interrupt.InterruptID) > 512 ||
				strings.ContainsRune(interrupt.InterruptID, '\x00') ||
				len(interrupt.AvailableActions) == 0 || len(interrupt.AvailableActions) > 8 {
				return ErrUnsupportedCurrentAgentStart
			}
			if _, duplicate := seen[interrupt.InterruptID]; duplicate {
				return ErrUnsupportedCurrentAgentStart
			}
			seen[interrupt.InterruptID] = struct{}{}
			for _, action := range interrupt.AvailableActions {
				if !currentRootHITLAction(action) {
					return ErrUnsupportedCurrentAgentStart
				}
			}
		}
		return nil
	}
	if len(target.AuthorizationRequests) == 0 ||
		len(target.AuthorizationRequests) > maxCurrentHITLDecisions || len(target.HITLInterrupts) != 0 {
		return ErrUnsupportedCurrentAgentStart
	}
	seen := make(map[string]struct{}, len(target.AuthorizationRequests))
	for _, request := range target.AuthorizationRequests {
		if request.InterruptID == "" || len(request.InterruptID) > 512 ||
			strings.ContainsRune(request.InterruptID, '\x00') ||
			(request.ToolCallID != "" && (len(request.ToolCallID) > 512 || strings.ContainsRune(request.ToolCallID, '\x00'))) ||
			len(request.AvailableActions) == 0 || len(request.AvailableActions) > 8 {
			return ErrUnsupportedCurrentAgentStart
		}
		if _, duplicate := seen[request.InterruptID]; duplicate {
			return ErrUnsupportedCurrentAgentStart
		}
		seen[request.InterruptID] = struct{}{}
		for _, action := range request.AvailableActions {
			if !currentAuthorizationAction(action) {
				return ErrUnsupportedCurrentAgentStart
			}
		}
	}
	if target.InterruptID != "" &&
		(len(target.AuthorizationRequests) != 1 ||
			target.AuthorizationRequests[0].InterruptID != target.InterruptID ||
			target.AuthorizationRequests[0].ToolCallID != target.ToolCallID ||
			!slices.Equal(target.AuthorizationRequests[0].AvailableActions, target.AvailableActions)) {
		return ErrUnsupportedCurrentAgentStart
	}
	if target.InterruptID == "" && (target.ToolCallID != "" || len(target.AvailableActions) != 0) {
		return ErrUnsupportedCurrentAgentStart
	}
	return nil
}

type CurrentContinuationResolver interface {
	ResolveCurrentContinuation(
		context.Context,
		CurrentContinuationResolveRequest,
	) (CurrentContinuationTarget, error)
}

type CurrentContinuationRequest struct {
	StaticPauseID      string
	StaticInputText    string
	StaticDecisions    []CurrentStaticLeafDecision
	ProjectID          objectids.ProjectID
	ActorUserID        objectids.UserID
	ConversationUUID   string
	ResponseMessageID  string
	ThreadID           string
	Action             string
	Value              string
	Kind               CurrentContinuationKind
	AuthorizationID    string
	MCPTokens          json.RawMessage
	IgnoredMCPServers  json.RawMessage
	DeclinedMCPServers json.RawMessage
	HITLDecisions      []CurrentHITLDecision
	// TriggerOrigin is how the caller authenticated (shared 0140), as the
	// start route records it: a PAT/API caller is `api`, never `manual`.
	TriggerOrigin executiondomain.TriggerOrigin
	// UnattendedContinuation is set only when Main starts the output-limit
	// continuation of a chain (ADR-0045), or the condition_resume link of a
	// chain's wait (Amendment 1); never from a request body.
	UnattendedContinuation *UnattendedContinuation
	// ConditionResume is set only by ConditionResumeAdmitter (ADR-0045
	// Amendment 1): the one decision is the condition card's continue with
	// the tool result. Never from a request body.
	ConditionResume *ConditionResumeTurn
}

func (request CurrentContinuationRequest) Validate() error {
	kind := request.normalizedKind()
	if !request.ProjectID.Valid() || !request.ActorUserID.Valid() || !request.TriggerOrigin.Valid() ||
		!validUUID(request.ConversationUUID) || !validUUID(request.ResponseMessageID) ||
		len(request.Value) > maxCurrentHITLValueBytes ||
		strings.ContainsRune(request.Value, '\x00') ||
		(request.ThreadID != "" && (len(request.ThreadID) > 256 || strings.ContainsRune(request.ThreadID, '\x00'))) {
		return ErrInvalidCurrentAgentStart
	}
	if kind == CurrentContinuationStatic {
		return request.validateStaticContinuation()
	}
	if request.StaticPauseID != "" || request.StaticInputText != "" || len(request.StaticDecisions) != 0 {
		return ErrInvalidCurrentAgentStart
	}
	if kind == CurrentContinuationHITL {
		if _, err := request.normalizedHITLDecisions(); err != nil ||
			request.AuthorizationID != "" || len(request.MCPTokens) != 0 ||
			len(request.IgnoredMCPServers) != 0 || len(request.DeclinedMCPServers) != 0 {
			return ErrInvalidCurrentAgentStart
		}
		return nil
	}
	if kind == CurrentContinuationOutputLimit {
		if request.ThreadID != "" || request.Action != "" || request.Value != "" ||
			request.AuthorizationID != "" || len(request.MCPTokens) != 0 ||
			len(request.IgnoredMCPServers) != 0 || len(request.DeclinedMCPServers) != 0 ||
			len(request.HITLDecisions) != 0 {
			return ErrInvalidCurrentAgentStart
		}
		return nil
	}
	if kind != CurrentContinuationAuthorization || request.Value != "" ||
		!validJSONObject(request.MCPTokens) ||
		!validJSONArray(request.IgnoredMCPServers) || !validJSONArray(request.DeclinedMCPServers) {
		return ErrInvalidCurrentAgentStart
	}
	_, err := request.normalizedAuthorizationDecisions()
	return err
}

func (request CurrentContinuationRequest) normalizedHITLDecisions() ([]CurrentHITLDecision, error) {
	if request.ConditionResume != nil {
		// A condition resume carries exactly the card's continue; continue is
		// never a root action a browser may send.
		if request.Action != "" || request.Value != "" || !validConditionDecisions(request.HITLDecisions) ||
			request.ConditionResume.Validate() != nil {
			return nil, ErrInvalidCurrentAgentStart
		}
		return append([]CurrentHITLDecision(nil), request.HITLDecisions...), nil
	}
	if len(request.HITLDecisions) == 0 {
		decision := CurrentHITLDecision{Action: request.Action, Value: request.Value}
		if !validCurrentHITLDecision(decision, false) {
			return nil, ErrInvalidCurrentAgentStart
		}
		return []CurrentHITLDecision{decision}, nil
	}
	if request.Action != "" || request.Value != "" || len(request.HITLDecisions) > maxCurrentHITLDecisions {
		return nil, ErrInvalidCurrentAgentStart
	}
	seen := make(map[string]struct{}, len(request.HITLDecisions))
	decisions := append([]CurrentHITLDecision(nil), request.HITLDecisions...)
	for _, decision := range decisions {
		if !validCurrentHITLDecision(decision, true) {
			return nil, ErrInvalidCurrentAgentStart
		}
		if _, duplicate := seen[decision.InterruptID]; duplicate {
			return nil, ErrInvalidCurrentAgentStart
		}
		seen[decision.InterruptID] = struct{}{}
	}
	return decisions, nil
}

// answersForTheChat are the actions that can be kept for the whole chat.
var answersForTheChat = []string{"approve", "reject", "block_with_comment"}

func validCurrentHITLDecision(decision CurrentHITLDecision, requireIdentity bool) bool {
	if decision.GuardrailType != "" || !currentRootHITLAction(decision.Action) || len(decision.Value) > maxCurrentHITLValueBytes ||
		strings.ContainsRune(decision.Value, '\x00') ||
		(decision.InThisChat && (!requireIdentity || !slices.Contains(answersForTheChat, decision.Action))) ||
		((decision.Action == "edit" || decision.Action == "block_with_comment" || decision.Action == "answer") && decision.Value == "") ||
		(decision.Action != "edit" && decision.Action != "block_with_comment" && decision.Action != "answer" && decision.Value != "") {
		return false
	}
	if !requireIdentity {
		return decision.InterruptID == "" && decision.ToolCallID == ""
	}
	return decision.InterruptID != "" && len(decision.InterruptID) <= 512 &&
		!strings.ContainsRune(decision.InterruptID, '\x00') &&
		(decision.ToolCallID == "" || (len(decision.ToolCallID) <= 512 && !strings.ContainsRune(decision.ToolCallID, '\x00')))
}

func validCurrentAuthorizationDecision(decision CurrentHITLDecision) bool {
	return decision.GuardrailType == "mcp_auth" &&
		currentAuthorizationAction(decision.Action) && decision.Value == "" &&
		decision.InterruptID != "" && len(decision.InterruptID) <= 512 &&
		!strings.ContainsRune(decision.InterruptID, '\x00') &&
		(decision.ToolCallID == "" ||
			(len(decision.ToolCallID) <= 512 && !strings.ContainsRune(decision.ToolCallID, '\x00')))
}

func (request CurrentContinuationRequest) normalizedAuthorizationDecisions() ([]CurrentHITLDecision, error) {
	if len(request.HITLDecisions) == 0 {
		decision := CurrentHITLDecision{
			InterruptID:   request.AuthorizationID,
			GuardrailType: "mcp_auth",
			Action:        request.Action,
		}
		if !validCurrentAuthorizationDecision(decision) {
			return nil, ErrInvalidCurrentAgentStart
		}
		return []CurrentHITLDecision{decision}, nil
	}
	if request.AuthorizationID != "" || request.Action != "" ||
		len(request.HITLDecisions) > maxCurrentHITLDecisions {
		return nil, ErrInvalidCurrentAgentStart
	}
	seen := make(map[string]struct{}, len(request.HITLDecisions))
	decisions := append([]CurrentHITLDecision(nil), request.HITLDecisions...)
	for _, decision := range decisions {
		if !validCurrentAuthorizationDecision(decision) {
			return nil, ErrInvalidCurrentAgentStart
		}
		if _, duplicate := seen[decision.InterruptID]; duplicate {
			return nil, ErrInvalidCurrentAgentStart
		}
		seen[decision.InterruptID] = struct{}{}
	}
	return decisions, nil
}

func decisionsMatchCurrentAuthorizationRequests(
	decisions []CurrentHITLDecision,
	requests []CurrentAuthorizationRequest,
) bool {
	if len(decisions) != len(requests) || len(decisions) == 0 {
		return false
	}
	remaining := make(map[string]CurrentAuthorizationRequest, len(requests))
	for _, request := range requests {
		remaining[request.InterruptID] = request
	}
	for index := range decisions {
		request, exists := remaining[decisions[index].InterruptID]
		if !exists || !slices.Contains(request.AvailableActions, decisions[index].Action) ||
			(decisions[index].ToolCallID != "" && decisions[index].ToolCallID != request.ToolCallID) {
			return false
		}
		decisions[index].ToolCallID = request.ToolCallID
		delete(remaining, decisions[index].InterruptID)
	}
	return len(remaining) == 0
}

func decisionsMatchCurrentHITLInterrupts(
	decisions []CurrentHITLDecision,
	interrupts []CurrentHITLInterrupt,
) bool {
	if len(decisions) != len(interrupts) || len(decisions) == 0 {
		return false
	}
	remaining := make(map[string]CurrentHITLInterrupt, len(interrupts))
	for _, interrupt := range interrupts {
		remaining[interrupt.InterruptID] = interrupt
	}
	for _, decision := range decisions {
		interruptID := decision.InterruptID
		if interruptID == "" && len(decisions) == 1 {
			interruptID = interrupts[0].InterruptID
		}
		interrupt, exists := remaining[interruptID]
		if !exists || !slices.Contains(interrupt.AvailableActions, decision.Action) {
			return false
		}
		delete(remaining, interruptID)
	}
	return len(remaining) == 0
}

func (request CurrentContinuationRequest) normalizedKind() CurrentContinuationKind {
	if request.Kind == "" {
		return CurrentContinuationHITL
	}
	return request.Kind
}

// CurrentContinueTurn is the immutable current-schema side of one bounded
// in-process HITL resume. The admission transaction rechecks every field while
// atomically consuming the exact pending card set and resuming the response.
type CurrentContinueTurn struct {
	ProjectID            objectids.ProjectID
	ActorUserID          objectids.UserID
	ConversationUUID     string
	TargetParticipantID  objectids.ParticipantID
	Kind                 CurrentRegenerationKind
	ApplicationID        objectids.ApplicationID
	ApplicationVersionID objectids.ApplicationVersionID
	QuestionID           string
	ResponseMessageID    string
	ExecutionGeneration  string
	ThreadID             string
	InterruptID          string
	Action               string
	ContinuationKind     CurrentContinuationKind
	HITLDecisions        json.RawMessage
	PipelineHITLReview   *CurrentPipelineHITLReview
	PipelineStaticPause  *CurrentPipelineStaticPause
	PipelineStaticTools  *CurrentPipelineStaticTools
	OutputLimitSequence  int64
	// ContextView is the view the continued run's input carries (issue
	// 1892): the input is rebuilt from the conversation as it stands, so the
	// admission re-records the answer's view with the resume. nil (a static
	// continuation, which reuses the original input) records nothing.
	ContextView *ContextViewRecord
	// ConditionResume marks a condition_resume continuation (ADR-0045
	// Amendment 1): its admission moves the wake and the wait and writes no
	// approval decision (Main, not a person, decided the card).
	ConditionResume *ConditionResumeTurn
}

// PipelineDecisionID is stable for retries of one direct review occurrence.
func (turn CurrentContinueTurn) PipelineDecisionID() string {
	if turn.PipelineHITLReview == nil {
		return ""
	}
	return currentTurnUUID(turn.ResponseMessageID, "pipeline-hitl-decision:"+turn.PipelineHITLReview.InterruptID)
}

// ProjectionResponseID keeps nested resumes in their existing response.
func (turn CurrentContinueTurn) ProjectionResponseID() string {
	if turn.PipelineHITLReview == nil {
		return turn.ResponseMessageID
	}
	return currentTurnUUID(turn.PipelineDecisionID(), "response-message")
}

func (turn CurrentContinueTurn) Validate() error {
	if !turn.ProjectID.Valid() || !turn.ActorUserID.Valid() || turn.TargetParticipantID.IsZero() ||
		!validUUID(turn.ConversationUUID) || !validUUID(turn.QuestionID) ||
		!validUUID(turn.ResponseMessageID) || !validStoredUUID(turn.ExecutionGeneration) ||
		turn.ThreadID == "" || len(turn.ThreadID) > 256 || strings.ContainsRune(turn.ThreadID, '\x00') {
		return ErrInvalidCurrentAgentStart
	}
	kind := turn.ContinuationKind
	if kind == "" {
		kind = CurrentContinuationHITL
	}
	if kind != CurrentContinuationHITL && kind != CurrentContinuationAuthorization &&
		kind != CurrentContinuationOutputLimit && kind != CurrentContinuationStatic {
		return ErrInvalidCurrentAgentStart
	}
	if kind == CurrentContinuationStatic {
		return turn.validateStaticContinuation()
	}
	if turn.PipelineStaticPause != nil || turn.PipelineStaticTools != nil {
		return ErrInvalidCurrentAgentStart
	}
	if review := turn.PipelineHITLReview; review != nil {
		var decisions []CurrentHITLDecision
		if kind != CurrentContinuationHITL || turn.Kind != CurrentRegenerationApplication ||
			!review.valid() || review.InterruptID != turn.InterruptID ||
			json.Unmarshal(turn.HITLDecisions, &decisions) != nil || len(decisions) != 1 ||
			decisions[0].InterruptID != review.InterruptID || decisions[0].ToolCallID != "" ||
			decisions[0].Action != turn.Action ||
			(turn.Action != "approve" && turn.Action != "reject" && turn.Action != "edit") {
			return ErrInvalidCurrentAgentStart
		}
	}
	if kind == CurrentContinuationOutputLimit {
		if len(turn.HITLDecisions) != 0 || turn.InterruptID != "" || turn.Action != "" ||
			turn.OutputLimitSequence <= 0 {
			return ErrInvalidCurrentAgentStart
		}
	}
	if condition := turn.ConditionResume; condition != nil {
		var decisions []CurrentHITLDecision
		if kind != CurrentContinuationHITL || turn.PipelineHITLReview != nil || condition.Validate() != nil ||
			json.Unmarshal(turn.HITLDecisions, &decisions) != nil || !validConditionDecisions(decisions) ||
			decisions[0].InterruptID != turn.InterruptID || turn.Action != ConditionResumeAction {
			return ErrInvalidCurrentAgentStart
		}
	} else if kind == CurrentContinuationHITL && !validCurrentHITLDecisionsJSON(turn.HITLDecisions) {
		return ErrInvalidCurrentAgentStart
	}
	if kind == CurrentContinuationAuthorization {
		var decisions []CurrentHITLDecision
		if json.Unmarshal(turn.HITLDecisions, &decisions) != nil ||
			!validCurrentAuthorizationDecisions(decisions) ||
			(len(decisions) == 1 &&
				(decisions[0].InterruptID != turn.InterruptID || decisions[0].Action != turn.Action)) ||
			(len(decisions) > 1 && (turn.InterruptID != "" || turn.Action != "")) {
			return ErrInvalidCurrentAgentStart
		}
	}
	switch turn.Kind {
	case CurrentRegenerationApplication:
		if !turn.ApplicationID.Valid() || !turn.ApplicationVersionID.Valid() {
			return ErrInvalidCurrentAgentStart
		}
	case CurrentRegenerationAdhoc:
		if !turn.ApplicationID.IsZero() || !turn.ApplicationVersionID.IsZero() {
			return ErrInvalidCurrentAgentStart
		}
	default:
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func validCurrentHITLDecisionsJSON(raw json.RawMessage) bool {
	var decisions []CurrentHITLDecision
	if json.Unmarshal(raw, &decisions) != nil || len(decisions) == 0 || len(decisions) > maxCurrentHITLDecisions {
		return false
	}
	seen := make(map[string]struct{}, len(decisions))
	for _, decision := range decisions {
		if !validCurrentHITLDecision(decision, true) {
			return false
		}
		if _, duplicate := seen[decision.InterruptID]; duplicate {
			return false
		}
		seen[decision.InterruptID] = struct{}{}
	}
	return true
}

func validCurrentAuthorizationDecisions(decisions []CurrentHITLDecision) bool {
	if len(decisions) == 0 || len(decisions) > maxCurrentHITLDecisions {
		return false
	}
	seen := make(map[string]struct{}, len(decisions))
	for _, decision := range decisions {
		if !validCurrentAuthorizationDecision(decision) {
			return false
		}
		if _, duplicate := seen[decision.InterruptID]; duplicate {
			return false
		}
		seen[decision.InterruptID] = struct{}{}
	}
	return true
}

func (turn *CurrentContinueTurn) Clone() *CurrentContinueTurn {
	if turn == nil {
		return nil
	}
	clone := *turn
	clone.HITLDecisions = bytes.Clone(turn.HITLDecisions)
	clone.PipelineHITLReview = turn.PipelineHITLReview.clone()
	clone.PipelineStaticPause = turn.PipelineStaticPause.clone()
	clone.PipelineStaticTools = turn.PipelineStaticTools.clone()
	clone.ContextView = turn.ContextView.Clone()
	clone.ConditionResume = turn.ConditionResume.Clone()
	return &clone
}

func (service *CurrentApplicationStartService) ContinueCurrentAgent(
	ctx context.Context,
	request CurrentContinuationRequest,
) (CurrentApplicationStartOutcome, error) {
	outcome, err := service.continueCurrentAgent(ctx, request)
	if err != nil {
		logExecutionFault(ctx, faults.ExecutionResumeFailed, err,
			slog.String("operation", "Resuming paused agent execution"),
			slog.String("project_id", request.ProjectID.String()),
			slog.String("conversation_uuid", request.ConversationUUID),
			slog.String("response_message_id", request.ResponseMessageID),
			slog.String("continuation_kind", string(request.normalizedKind())),
		)
	}
	return outcome, err
}

func (service *CurrentApplicationStartService) continueCurrentAgent(
	ctx context.Context,
	request CurrentContinuationRequest,
) (CurrentApplicationStartOutcome, error) {
	if err := request.Validate(); err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	target, err := service.continuationResolver.ResolveCurrentContinuation(
		ctx,
		CurrentContinuationResolveRequest{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID:  request.ConversationUUID,
			ResponseMessageID: request.ResponseMessageID,
			Kind:              request.normalizedKind(),
			AuthorizationID:   request.AuthorizationID,
			StaticTools:       len(request.StaticDecisions) != 0,
		},
	)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	targetKind := target.ContinuationKind
	if targetKind == "" {
		targetKind = CurrentContinuationHITL
	}
	if err := target.Validate(); err != nil || targetKind != request.normalizedKind() ||
		(request.ThreadID != "" && request.ThreadID != target.ThreadID) {
		return CurrentApplicationStartOutcome{}, ErrUnsupportedCurrentAgentStart
	}
	var decisions []CurrentHITLDecision
	if request.normalizedKind() == CurrentContinuationHITL {
		decisions, err = request.normalizedHITLDecisions()
		if err != nil || !decisionsMatchCurrentHITLInterrupts(decisions, target.HITLInterrupts) {
			return CurrentApplicationStartOutcome{}, ErrUnsupportedCurrentAgentStart
		}
	} else if request.normalizedKind() == CurrentContinuationAuthorization {
		decisions, err = request.normalizedAuthorizationDecisions()
		if err != nil || !decisionsMatchCurrentAuthorizationRequests(decisions, target.AuthorizationRequests) {
			return CurrentApplicationStartOutcome{}, ErrUnsupportedCurrentAgentStart
		}
	}

	if request.normalizedKind() == CurrentContinuationStatic && len(request.StaticDecisions) == 0 &&
		(target.PipelineStaticPause == nil || target.PipelineStaticPause.Proof.PauseID != request.StaticPauseID) {
		return CurrentApplicationStartOutcome{}, ErrUnsupportedCurrentAgentStart
	}

	input, turn, capabilityID, err := service.currentContinuationInput(ctx, request, target, decisions)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	projectID := request.ProjectID.String()
	actorID := request.ActorUserID.String()
	idempotencyKey := currentContinuationIdempotencyKey(
		request.ResponseMessageID,
		input.HitlDecisions,
		request.AuthorizationID,
		request.Action,
	)
	if request.normalizedKind() == CurrentContinuationStatic {
		selected := request.StaticPauseID
		if len(request.StaticDecisions) != 0 {
			ids := make([]string, 0, len(request.StaticDecisions))
			for _, decision := range request.StaticDecisions {
				ids = append(ids, decision.PauseID)
			}
			slices.Sort(ids)
			selected = strings.Join(ids, "\x00")
		}
		idempotencyKey = currentStaticContinuationIdempotencyKey(request.ResponseMessageID, selected)
	}
	if request.normalizedKind() == CurrentContinuationOutputLimit {
		idempotencyKey = currentOutputContinuationIdempotencyKey(
			request.ResponseMessageID,
			target.OutputLimitSequence,
		)
	}
	if condition := request.ConditionResume; condition != nil {
		idempotencyKey = ConditionResumeIdempotencyKey(request.ResponseMessageID, condition.WaitID)
		if input.Meta, err = conditionResumeMeta(input.GetMeta(), request.ResponseMessageID, condition.WaitID); err != nil {
			return CurrentApplicationStartOutcome{}, ErrInvalidCurrentAgentStart
		}
		// The parked run's counters (A1.2): the worker's meter starts from
		// them, for an automatic and a person's resume alike.
		input.RunCapsCarried = condition.Clone().RunCaps
		turn.ConditionResume = condition.Clone()
	}
	var chain *UnattendedAdmission
	if request.UnattendedContinuation != nil {
		conditionLink := request.ConditionResume != nil &&
			request.UnattendedContinuation.Kind == unattended.LinkConditionResume
		if request.normalizedKind() != CurrentContinuationOutputLimit && !conditionLink {
			return CurrentApplicationStartOutcome{}, ErrInvalidCurrentAgentStart
		}
		// A heartbeat chain's output-limit continuation keeps the heartbeat
		// floor: nobody waits on it either (ADR-0050 decision 2).
		if start := request.UnattendedContinuation.Chain.Grant.Start; start != nil && start.Heartbeat {
			input.Floor = heartbeatFloor(input.Floor, true)
		}
		var grant *runtimev1.UnattendedGrantV1
		grant, chain, err = service.admitUnattended(ctx, unattendedTarget{
			continuation: request.UnattendedContinuation, capabilityID: capabilityID, input: input,
			projectID: request.ProjectID, actorUserID: request.ActorUserID,
			conversationUUID: request.ConversationUUID, responseMessageID: turn.ProjectionResponseID(),
			triggerOrigin: request.TriggerOrigin,
		})
		if err != nil {
			return CurrentApplicationStartOutcome{}, err
		}
		if conditionLink && chain != nil && chain.Continue != nil && !request.ConditionResume.Counted() {
			// Continue now: a link, but not a counted continuation (A1.11).
			chain.Continue.Uncounted = true
		}
		input.UnattendedGrant = grant
	}
	outcome, err := service.admissions.Submit(ctx, SubmitRequest{
		Unattended: chain,
		Identity: executionapp.AdmissionIdentity{
			TenantID: projectID, ResourceProjectID: projectID,
			ProjectionProjectID: projectID, ActorID: actorID,
		},
		IdempotencyKey: idempotencyKey,
		CapabilityID:   capabilityID, ClientStreamID: request.ConversationUUID,
		ClientMessageID: turn.ProjectionResponseID(), SIOEvent: "chat_continue_predict",
		Input: input, CurrentContinueTurn: turn,
		TriggerOrigin: request.TriggerOrigin,
	})
	if err != nil {
		// A governed resume that admission refuses never runs again: settle
		// the paused turn so the approval card does not wait on a decision
		// every answer to which is refused (#1485). The caller still gets
		// the refusal.
		var governed *GovernedCredentialAdmissionError
		if errors.As(err, &governed) {
			service.settleGovernedRefusal(ctx, request, governed)
		}
		return CurrentApplicationStartOutcome{}, err
	}
	logExecutionAction(withExecutionSupportRef(ctx, outcome.ExecutionID),
		"Resuming paused agent execution",
		slog.String("project_id", request.ProjectID.String()),
		slog.String("conversation_uuid", request.ConversationUUID),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", turn.ProjectionResponseID()),
		slog.String("continuation_kind", string(request.normalizedKind())),
		slog.String("application_id", turn.ApplicationID.String()),
		slog.String("application_version_id", turn.ApplicationVersionID.String()),
		slog.Bool("created", outcome.Created),
	)
	return CurrentApplicationStartOutcome{
		ExecutionID: outcome.ExecutionID, CommandID: outcome.CommandID,
		ResponseMessageID: turn.ProjectionResponseID(), Created: outcome.Created,
	}, nil
}

func (service *CurrentApplicationStartService) currentContinuationInput(
	ctx context.Context,
	request CurrentContinuationRequest,
	target CurrentContinuationTarget,
	decisions []CurrentHITLDecision,
) (*runtimev1.AgentExecutionInputV1, *CurrentContinueTurn, string, error) {
	if request.normalizedKind() == CurrentContinuationStatic {
		if len(request.StaticDecisions) != 0 {
			return service.currentStaticToolContinuationInput(ctx, request, target)
		}
		return service.currentStaticContinuationInput(ctx, request, target)
	}
	projectID := request.ProjectID
	actorUserID := request.ActorUserID
	if !projectID.Valid() || !actorUserID.Valid() {
		return nil, nil, "", ErrUnsupportedCurrentAgentStart
	}
	policy, err := service.loadContinuationContext(ctx, request, target)
	if err != nil {
		return nil, nil, "", err
	}
	turn := &CurrentContinueTurn{
		ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
		ConversationUUID:    request.ConversationUUID,
		TargetParticipantID: target.TargetParticipantID, Kind: target.Kind,
		QuestionID: target.QuestionID, ResponseMessageID: request.ResponseMessageID,
		ExecutionGeneration: target.ExecutionGeneration, ThreadID: target.ThreadID,
		ContinuationKind:    request.normalizedKind(),
		OutputLimitSequence: target.OutputLimitSequence,
		PipelineHITLReview:  target.PipelineHITLReview.clone(),
	}
	var input *runtimev1.AgentExecutionInputV1
	var capabilityID string
	// Resolved once for the whole branch below. A resume and a regenerate are
	// executions like any other: the sensitive-tool policy governs what the
	// agent may do WITHOUT asking, and a resumed turn that arrived without one
	// would run the rest of its tool calls unguarded — on the very path a user
	// reached by answering an authorization prompt.
	toolkitGuardrails, err := service.resolveToolkitGuardrails(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	switch target.Kind {
	case CurrentRegenerationApplication:
		start := CurrentApplicationStartRequest{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID:    request.ConversationUUID,
			TargetParticipantID: target.TargetParticipantID,
			QuestionID:          target.QuestionID, UserInput: target.UserInput,
			replayedInput: true,
		}
		resolved, err := service.resolver.ResolveCurrentApplication(ctx, start)
		if err != nil {
			return nil, nil, "", err
		}
		originalSource, sourceErr := service.restoreContinuationSource(ctx, RootSourceRestoreRequest{request.ProjectID, request.ActorUserID, request.ConversationUUID, request.ResponseMessageID, target.ExecutionGeneration})
		if sourceErr != nil {
			return nil, nil, "", sourceErr
		}
		if originalSource != nil && originalSource.Reference.Kind != "saved_application" {
			return nil, nil, "", unsupportedStart("original source is not a saved application")
		}
		resolved.OriginalSource = nil
		if originalSource != nil {
			resolved.OriginalSource = &originalSource.Reference
			resolved.ApplicationID = originalSource.Reference.ApplicationID
			resolved.ApplicationVersionID = originalSource.Reference.VersionID
			resolved.VersionDetails = originalSource.RuntimeVersionDetails
		}
		frozen, err := service.freezeAdmitted(
			ctx,
			CurrentApplicationVersionFreezeRequest{
				ProjectID: projectID, ActorUserID: actorUserID,
				VersionDetails:    resolved.VersionDetails,
				InternalTools:     resolved.InternalTools,
				ContinuationScope: ContinuationScope(request.ConversationUUID, request.ResponseMessageID),
				Delegated:         resolved.DelegatedChild,
			},
			resolved.ApplicationID,
		)
		if err != nil {
			return nil, nil, "", err
		}
		resolved.VersionDetails = frozen
		start.attachedSkillPackages, err = service.resolveAttachedSkillPackages(ctx, request.ProjectID, resolved.VersionDetails)
		if err != nil {
			return nil, nil, "", err
		}
		// #870: the person's memories are recalled on turn START only:
		// ContinueCurrentAgent resumes an interrupted (e.g. HITL-paused) turn
		// that already began with whatever recall its own start performed, so
		// "" for them. #1659: the agent's own notes are resolved again, for
		// the turn's own input and the frozen version it runs, so the
		// continued run has the notes the paused one had.
		agentMemory := service.resolveAgentMemory(
			ctx, request.ProjectID, resolved.ApplicationID, request.ConversationUUID,
			currentMemoryRecallUserInputText(target.UserInput), frozen,
		)
		// #946: project context is NOT a per-turn recall like memories —
		// it is standing project configuration, so a resumed or
		// regenerated turn in the same project must carry the same
		// context the original start carried. Read here rather than
		// passed "" (projectcontext.go's header).
		projectContext := service.resolveCurrentProjectContextText(ctx, request.ProjectID)
		if agentMemory.Text != "" {
			projectContext = agentmemory.Neutralize(projectContext)
		}
		var view ReaderView
		input, view, err = currentApplicationInputWithView(start, resolved, toolkitGuardrails, nil,
			agentMemory.Text, projectContext)
		if err != nil {
			return nil, nil, "", err
		}
		if err := service.attachFrozenDBActionSnapshot(
			ctx, request.ProjectID, request.ActorUserID,
			resolved.ApplicationID, resolved.ApplicationVersionID, input,
		); err != nil {
			return nil, nil, "", err
		}
		input.RecalledMemory, input.RecalledMemoryTag = recalledMemoryInput(agentMemory, input.GetApplication())
		turn.ApplicationID = resolved.ApplicationID
		turn.ApplicationVersionID = resolved.ApplicationVersionID
		// #1892: an agent's continued run reconciles the conversation as it
		// stands now, so its answer's view is this one. A pipeline resumes
		// from its checkpoint with the view it started with (the worker never
		// re-seeds it), so its start's record stays the true one.
		if !currentApplicationInstructionsAreAGraph(resolved.VersionDetails) {
			turn.ContextView = newContextViewRecord(target.TargetParticipantID, resolved.ParticipantContextHistory, view, input)
		}
		capabilityID = executiondomain.AgentApplicationCapability
	case CurrentRegenerationAdhoc:
		settings, settingsErr := continuationAdhocSettings(policy)
		if settingsErr != nil {
			return nil, nil, "", settingsErr
		}
		start := CurrentAdhocStartRequest{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID:    request.ConversationUUID,
			TargetParticipantID: target.TargetParticipantID,
			QuestionID:          target.QuestionID, UserInput: target.UserInput,
			LLMSettings: settings,
		}
		resolved, err := service.adhocResolver.ResolveCurrentAdhoc(ctx, start)
		if err != nil {
			return nil, nil, "", err
		}
		originalSource, sourceErr := service.restoreContinuationSource(ctx, RootSourceRestoreRequest{request.ProjectID, request.ActorUserID, request.ConversationUUID, request.ResponseMessageID, target.ExecutionGeneration})
		if sourceErr != nil {
			return nil, nil, "", sourceErr
		}
		if originalSource != nil && originalSource.Reference.Kind != "ephemeral_definition" {
			return nil, nil, "", unsupportedStart("original source is not a ephemeral definition")
		}
		resolved.OriginalSource = nil
		if originalSource != nil {
			resolved.OriginalSource = &originalSource.Reference
			resolved.Instructions = originalSource.Instructions
		}
		if policy != nil {
			resolved.LLMSettings = json.RawMessage(`{}`)
		}
		snapshot, err := currentAdhocSnapshot(start.LLMSettings, resolved)
		if err != nil {
			return nil, nil, "", err
		}
		if originalSource != nil {
			snapshot = originalSource.RuntimeVersionDetails
		}
		frozen, fellBack, err := service.freezeAdmittedWithFallback(
			ctx,
			CurrentApplicationVersionFreezeRequest{
				ProjectID: projectID, ActorUserID: actorUserID,
				VersionDetails:    snapshot,
				ContinuationScope: ContinuationScope(request.ConversationUUID, request.ResponseMessageID),
			},
			objectids.ApplicationID{},
		)
		if err != nil {
			return nil, nil, "", err
		}
		if policy != nil {
			if err := validateContinuationModelSelection(settings, frozen, fellBack); err != nil {
				return nil, nil, "", err
			}
		}
		var view ReaderView
		input, view, err = currentAdhocInputWithView(start, resolved, frozen, toolkitGuardrails, nil, "", // #870: see currentApplicationInput's continuation call site
			// #946: project context is NOT a per-turn recall like memories —
			// it is standing project configuration, so a resumed or
			// regenerated turn in the same project must carry the same
			// context the original start carried. Read here rather than
			// passed "" (projectcontext.go's header).
			service.resolveCurrentProjectContextText(ctx, request.ProjectID))
		if err != nil {
			return nil, nil, "", err
		}
		turn.ContextView = newContextViewRecord(target.TargetParticipantID, "", view, input)
		capabilityID = executiondomain.AgentAdhocCapability
	default:
		return nil, nil, "", ErrUnsupportedCurrentAgentStart
	}

	if err := restoreContinuationContext(policy, input); err != nil {
		return nil, nil, "", err
	}
	if err := service.revalidateContinuationSummaryModel(ctx, projectID, actorUserID, input); err != nil {
		return nil, nil, "", err
	}
	input.ThreadId = stringPointer(target.ThreadID)
	input.ExecutionGeneration = stringPointer(target.ExecutionGeneration)
	input.ShouldContinue = true
	if request.normalizedKind() == CurrentContinuationOutputLimit {
		encodedTruncatedContent, err := json.Marshal(target.TruncatedContent)
		if err != nil {
			return nil, nil, "", ErrInvalidCurrentAgentStart
		}
		input.TruncatedContent = encodedTruncatedContent
	} else if request.normalizedKind() == CurrentContinuationAuthorization {
		slices.SortFunc(decisions, func(left, right CurrentHITLDecision) int {
			return strings.Compare(left.InterruptID, right.InterruptID)
		})
		encodedDecisions, err := json.Marshal(decisions)
		if err != nil {
			return nil, nil, "", ErrInvalidCurrentAgentStart
		}
		if len(decisions) == 1 {
			turn.InterruptID = decisions[0].InterruptID
			turn.Action = decisions[0].Action
			input.HitlAction = stringPointer(decisions[0].Action)
			input.HitlValue = stringPointer("")
		}
		turn.HITLDecisions = bytes.Clone(encodedDecisions)
		input.HitlResume = true
		input.HitlDecisions = encodedDecisions
		input.McpTokens = bytes.Clone(request.MCPTokens)
		input.IgnoredMcpServers = bytes.Clone(request.IgnoredMCPServers)
		input.UserDeclinedMcpServers = bytes.Clone(request.DeclinedMCPServers)
	} else {
		for index := range decisions {
			if decisions[index].InterruptID == "" && len(target.HITLInterrupts) == 1 {
				decisions[index].InterruptID = target.HITLInterrupts[0].InterruptID
			}
		}
		// One logical decision set must produce one durable idempotency input even
		// when a browser reconstructs the visible cards in a different order.
		slices.SortFunc(decisions, func(left, right CurrentHITLDecision) int {
			return strings.Compare(left.InterruptID, right.InterruptID)
		})
		encodedDecisions, err := json.Marshal(decisions)
		if err != nil {
			return nil, nil, "", ErrInvalidCurrentAgentStart
		}
		input.HitlResume = true
		if len(decisions) == 1 {
			input.HitlAction = stringPointer(decisions[0].Action)
			input.HitlValue = stringPointer(decisions[0].Value)
			turn.Action = decisions[0].Action
			turn.InterruptID = decisions[0].InterruptID
		}
		turn.HITLDecisions = bytes.Clone(encodedDecisions)
		for index := range decisions {
			decisions[index].InThisChat = false
		}
		if input.HitlDecisions, err = json.Marshal(decisions); err != nil {
			return nil, nil, "", ErrInvalidCurrentAgentStart
		}
	}
	return input, turn, capabilityID, nil
}

func currentRootHITLAction(action string) bool {
	switch action {
	case "approve", "reject", "edit", "block_with_comment", "answer":
		return true
	default:
		return false
	}
}

func currentAuthorizationAction(action string) bool {
	return action == "authorize" || action == "skip"
}

func currentContinuationIdempotencyKey(
	responseID string,
	decisions json.RawMessage,
	authorizationID string,
	authorizationAction string,
) string {
	digest := sha256.New()
	_, _ = digest.Write(decisions)
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write([]byte(authorizationID))
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write([]byte(authorizationAction))
	sum := digest.Sum(nil)
	return "continue/" + responseID + "/" + hex.EncodeToString(sum[:16])
}

func currentOutputContinuationIdempotencyKey(responseID string, sequence int64) string {
	return "continue-output/" + responseID + "/" + strconv.FormatInt(sequence, 10)
}

func stringPointer(value string) *string {
	return &value
}
