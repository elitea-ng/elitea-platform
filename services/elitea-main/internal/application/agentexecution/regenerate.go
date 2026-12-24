package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"math"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

type CurrentRegenerationKind string

const (
	CurrentRegenerationApplication CurrentRegenerationKind = "application"
	CurrentRegenerationAdhoc       CurrentRegenerationKind = "adhoc"
)

type CurrentRegenerationResolveRequest struct {
	ProjectID         objectids.ProjectID
	ActorUserID       int64
	ResponseMessageID string
}

func (request CurrentRegenerationResolveRequest) Validate() error {
	if request.ProjectID <= 0 || request.ActorUserID <= 0 ||
		!validUUID(request.ResponseMessageID) {
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

type CurrentRegenerationTarget struct {
	Kind                CurrentRegenerationKind
	ConversationUUID    string
	TargetParticipantID int64
	QuestionID          string
	UserInput           string
	// QuestionIsOwn: the regenerated answer's own turn wrote QuestionID (no
	// earlier answer replies to it), so the regeneration names it to the
	// worker as this turn's question (issue 1903). False for a later
	// addressed agent, which answers the person's existing question.
	QuestionIsOwn bool
	// ThreadID is the worker session thread the regenerated answer ran in
	// (issue 1869), "" for an answer that settled none. The regeneration
	// reuses it, as a continuation does, so the agent's session is the one
	// its first answer wrote.
	ThreadID string
}

func (target CurrentRegenerationTarget) Validate() error {
	if (target.Kind != CurrentRegenerationApplication && target.Kind != CurrentRegenerationAdhoc) ||
		target.TargetParticipantID <= 0 || !validUUID(target.ConversationUUID) ||
		!validUUID(target.QuestionID) ||
		!validCurrentAgentText(target.UserInput, maxCurrentAgentUserInputBytes) {
		return ErrUnsupportedCurrentAgentStart
	}
	return nil
}

type CurrentRegenerationResolver interface {
	ResolveCurrentRegeneration(
		context.Context,
		CurrentRegenerationResolveRequest,
	) (CurrentRegenerationTarget, error)
}

type CurrentRegenerationRequest struct {
	ProjectID              objectids.ProjectID
	ActorUserID            int64
	ConversationUUID       string
	QuestionID             string
	ResponseMessageID      string
	RegenerationID         string
	RequestedParticipantID int64
	LLMSettings            json.RawMessage
	MCPTokens              json.RawMessage
	// EditedQuestion is the rewritten question this regeneration runs from
	// (issue 980), or the zero value for the ordinary retry. Its presence is
	// what makes a regeneration an EDIT: the turn runs from `Text` instead of
	// the stored question, and the admission transaction writes that text onto
	// the question row so the transcript and the run agree.
	EditedQuestion CurrentRegenerationEdit
	// TriggerOrigin is how the caller authenticated (shared 0140), as the
	// start route records it: a PAT/API caller is `api`, never `manual`.
	// Personal memory is decided from it (only a `manual` chat turn).
	TriggerOrigin executiondomain.TriggerOrigin
}

// CurrentRegenerationEdit is one rewritten question item, in the shape the
// browser sends it (`updated_items`, one `text_message` entry).
//
// ItemUUID is OPTIONAL and is the item being edited. A question the browser is
// still holding from the send that created it carries no stored item, so the
// client cannot name one — the admission then rewrites the question's first
// text item. When the client DOES name one, it must belong to the question
// being regenerated; anything else is refused rather than applied to whatever
// row the uuid happens to hit.
type CurrentRegenerationEdit struct {
	Text     string
	ItemUUID string
}

// Requested is true when this regeneration carries a rewritten question.
func (edit CurrentRegenerationEdit) Requested() bool { return edit.Text != "" }

func (edit CurrentRegenerationEdit) Validate() error {
	if !edit.Requested() {
		// An absent edit is the ordinary retry. It must not carry an item id
		// either: a uuid with no text is a malformed request, not a rewrite of
		// nothing.
		if edit.ItemUUID != "" {
			return ErrInvalidCurrentAgentStart
		}
		return nil
	}
	if !validCurrentAgentText(edit.Text, maxCurrentAgentUserInputBytes) ||
		(edit.ItemUUID != "" && !validUUID(edit.ItemUUID)) {
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func (request CurrentRegenerationRequest) Validate() error {
	if request.ProjectID <= 0 || request.ActorUserID <= 0 ||
		request.RequestedParticipantID < 0 ||
		!validUUID(request.ConversationUUID) || !validUUID(request.QuestionID) ||
		!validUUID(request.ResponseMessageID) || !validUUID(request.RegenerationID) ||
		!validJSONObject(request.LLMSettings) || !validCurrentMCPTokens(request.MCPTokens) ||
		!request.TriggerOrigin.Valid() {
		return ErrInvalidCurrentAgentStart
	}
	return request.EditedQuestion.Validate()
}

// CurrentRegenerateTurn is the immutable current-schema replacement side of a
// regeneration admission. The response UUID is reused; the question and
// conversation identities never come from the browser without a database
// ownership and reply-edge recheck in the admission transaction.
type CurrentRegenerateTurn struct {
	ProjectID            objectids.ProjectID
	ActorUserID          int64
	ConversationUUID     string
	TargetParticipantID  int64
	Kind                 CurrentRegenerationKind
	ApplicationID        objectids.ApplicationID
	ApplicationVersionID objectids.ApplicationVersionID
	QuestionID           string
	ResponseMessageID    string
	ExecutionGeneration  string
	// EditedQuestion (issue 980) is written onto the question row by the same
	// transaction that resets the answer, so an edited question and the run
	// that answers it commit together or not at all. Zero for a retry, and the
	// admission then touches no question text.
	EditedQuestion CurrentRegenerationEdit
	// ContextView is the view the regenerated run's input carries (issue
	// 1669); the admission replaces the response's record with it.
	ContextView *ContextViewRecord
}

func (turn CurrentRegenerateTurn) Validate() error {
	if turn.ProjectID <= 0 || turn.ActorUserID <= 0 || turn.TargetParticipantID <= 0 ||
		!validUUID(turn.ConversationUUID) || !validUUID(turn.QuestionID) ||
		!validUUID(turn.ResponseMessageID) || !validUUID(turn.ExecutionGeneration) {
		return ErrInvalidCurrentAgentStart
	}
	if err := turn.EditedQuestion.Validate(); err != nil {
		return err
	}
	switch turn.Kind {
	case CurrentRegenerationApplication:
		if turn.ApplicationID <= 0 || turn.ApplicationVersionID <= 0 {
			return ErrInvalidCurrentAgentStart
		}
	case CurrentRegenerationAdhoc:
		if turn.ApplicationID != 0 || turn.ApplicationVersionID != 0 {
			return ErrInvalidCurrentAgentStart
		}
	default:
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func (turn *CurrentRegenerateTurn) Clone() *CurrentRegenerateTurn {
	if turn == nil {
		return nil
	}
	clone := *turn
	clone.ContextView = turn.ContextView.Clone()
	return &clone
}

func (service *CurrentApplicationStartService) RegenerateCurrentAgent(
	ctx context.Context,
	request CurrentRegenerationRequest,
) (CurrentApplicationStartOutcome, error) {
	outcome, err := service.regenerateCurrentAgent(ctx, request)
	if err != nil {
		logExecutionFault(ctx, faults.ExecutionLaunchFailed, err,
			slog.String("operation", "Regenerating agent execution response"),
			slog.Int64("project_id", request.ProjectID.Int64()),
			slog.String("conversation_uuid", request.ConversationUUID),
			slog.String("response_message_id", request.ResponseMessageID),
			slog.String("question_id", request.QuestionID),
		)
	}
	return outcome, err
}

func (service *CurrentApplicationStartService) regenerateCurrentAgent(
	ctx context.Context,
	request CurrentRegenerationRequest,
) (CurrentApplicationStartOutcome, error) {
	if err := request.Validate(); err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	target, err := service.regenerationResolver.ResolveCurrentRegeneration(
		ctx,
		CurrentRegenerationResolveRequest{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ResponseMessageID: request.ResponseMessageID,
		},
	)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	if err := target.Validate(); err != nil ||
		target.ConversationUUID != request.ConversationUUID ||
		target.QuestionID != request.QuestionID ||
		(request.RequestedParticipantID > 0 && target.TargetParticipantID != request.RequestedParticipantID) ||
		request.ProjectID > math.MaxInt32 || request.ActorUserID > math.MaxInt32 ||
		target.TargetParticipantID > math.MaxInt32 {
		return CurrentApplicationStartOutcome{}, ErrUnsupportedCurrentAgentStart
	}

	input, turn, capabilityID, err := service.currentRegenerationInput(ctx, request, target)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	projectID := strconv.FormatInt(request.ProjectID.Int64(), 10)
	actorID := strconv.FormatInt(request.ActorUserID, 10)
	outcome, err := service.admissions.Submit(ctx, SubmitRequest{
		Identity: executionapp.AdmissionIdentity{
			TenantID: projectID, ResourceProjectID: projectID,
			ProjectionProjectID: projectID, ActorID: actorID,
		},
		IdempotencyKey: "regenerate/" + request.ResponseMessageID + "/" + request.RegenerationID,
		CapabilityID:   capabilityID, ClientStreamID: target.ConversationUUID,
		ClientMessageID: request.ResponseMessageID, SIOEvent: "chat_predict",
		Input: input, CurrentRegenerateTurn: turn,
		TriggerOrigin: request.TriggerOrigin,
	})
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	logExecutionAction(withExecutionSupportRef(ctx, outcome.ExecutionID),
		"Regenerating agent execution response",
		slog.Int64("project_id", request.ProjectID.Int64()),
		slog.String("conversation_uuid", target.ConversationUUID),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", request.ResponseMessageID),
		slog.String("capability_id", capabilityID),
		slog.Bool("created", outcome.Created),
	)
	return CurrentApplicationStartOutcome{
		ExecutionID: outcome.ExecutionID, CommandID: outcome.CommandID,
		ResponseMessageID: request.ResponseMessageID, Created: outcome.Created,
	}, nil
}

func (service *CurrentApplicationStartService) currentRegenerationInput(
	ctx context.Context,
	request CurrentRegenerationRequest,
	target CurrentRegenerationTarget,
) (*runtimev1.AgentExecutionInputV1, *CurrentRegenerateTurn, string, error) {
	// Narrow the ids once, before the branch, because BOTH arms freeze a version
	// with them. int64->int32 truncates silently and these address rows, so an
	// out-of-range value would freeze against a DIFFERENT, valid project rather
	// than fail. Refusing is the only correct answer: the columns are Postgres
	// `integer`, so such an id cannot denote a real row.
	projectID32, ok := narrowRowID(request.ProjectID.Int64())
	if !ok {
		return nil, nil, "", ErrInvalidCurrentAgentStart
	}
	actorUserID32, ok := narrowRowID(request.ActorUserID)
	if !ok {
		return nil, nil, "", ErrInvalidCurrentAgentStart
	}
	turn := &CurrentRegenerateTurn{
		ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
		ConversationUUID:    target.ConversationUUID,
		TargetParticipantID: target.TargetParticipantID, Kind: target.Kind,
		QuestionID: target.QuestionID, ResponseMessageID: request.ResponseMessageID,
		ExecutionGeneration: request.RegenerationID,
		EditedQuestion:      request.EditedQuestion,
	}
	// THE TEXT THE TURN RUNS FROM (issue 980). An edit answers the question as
	// rewritten; a retry answers the question as stored. Taken here, once, so
	// both arms of the switch below — application and adhoc — cannot come to
	// disagree about which text this regeneration is about.
	userInput := target.UserInput
	if request.EditedQuestion.Requested() {
		userInput = request.EditedQuestion.Text
	}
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
			MCPTokens: request.MCPTokens,
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID:    target.ConversationUUID,
			TargetParticipantID: target.TargetParticipantID,
			QuestionID:          target.QuestionID, UserInput: userInput,
			// An edited question is new text and is refused like a send.
			replayedInput: !request.EditedQuestion.Requested(),
		}
		resolved, err := service.resolver.ResolveCurrentApplication(ctx, start)
		if err != nil {
			return nil, nil, "", err
		}
		// Regeneration admits a new run; capture its resolved source before freeze.
		if err = service.captureApplicationSource(ctx, request.ProjectID, objectids.ProjectIDFromInt64(request.ActorUserID), &resolved); err != nil {
			return nil, nil, "", err
		}
		frozen, contextSettings, err := service.freezeVersionWithContext(
			ctx,
			CurrentApplicationVersionFreezeRequest{
				ProjectID: objectids.ProjectIDFromInt64(int64(projectID32)), ActorUserID: int32(actorUserID32),
				VersionDetails: resolved.VersionDetails,
				InternalTools:  resolved.InternalTools,
				Delegated:      resolved.DelegatedChild,
			},
			target.ConversationUUID,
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
		start.QuestionID = request.RegenerationID
		// #870: the person's memories are recalled on turn START only (see
		// continue.go's call site), so "" for them. #1659: the agent's own
		// notes are resolved again, for the same input and the same version,
		// so a regenerated answer runs with the notes the first one had.
		agentMemory := service.resolveAgentMemory(
			ctx, request.ProjectID, resolved.ApplicationID, target.ConversationUUID,
			currentMemoryRecallUserInputText(userInput), frozen,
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
		input, view, err := currentApplicationInputWithView(start, resolved, toolkitGuardrails, nil,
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
		input.ContextSettings = contextSettings
		input.IsRegenerate = true
		input.CurrentMessageId = regeneratedQuestionID(target)
		// Issue 1869: the regenerated answer runs in the session thread its
		// first answer ran in; no conversation read decides it again.
		sessionThread := regenerationSessionThread(target)
		input.ThreadId = &sessionThread
		input.RecalledMemory, input.RecalledMemoryTag = recalledMemoryInput(agentMemory, input.GetApplication())
		turn.ApplicationID = resolved.ApplicationID
		turn.ApplicationVersionID = resolved.ApplicationVersionID
		turn.ContextView = newContextViewRecord(target.TargetParticipantID, resolved.ParticipantContextHistory, view, input)
		return input, turn, executiondomain.AgentApplicationCapability, nil
	case CurrentRegenerationAdhoc:
		start := CurrentAdhocStartRequest{
			MCPTokens: request.MCPTokens,
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID:    target.ConversationUUID,
			TargetParticipantID: target.TargetParticipantID,
			QuestionID:          target.QuestionID, UserInput: userInput,
			LLMSettings: request.LLMSettings,
		}
		resolved, err := service.adhocResolver.ResolveCurrentAdhoc(ctx, start)
		if err != nil {
			return nil, nil, "", err
		}
		snapshot, err := currentAdhocSnapshot(request.LLMSettings, resolved)
		if err != nil {
			return nil, nil, "", err
		}
		if err = service.captureAdhocSource(ctx, request.ProjectID.Int64(), request.ActorUserID, &resolved, snapshot); err != nil {
			return nil, nil, "", err
		}
		frozen, contextSettings, err := service.freezeVersionWithContext(
			ctx,
			CurrentApplicationVersionFreezeRequest{
				ProjectID: objectids.ProjectIDFromInt64(int64(projectID32)), ActorUserID: int32(actorUserID32),
				VersionDetails: snapshot,
			},
			target.ConversationUUID,
			0,
		)
		if err != nil {
			return nil, nil, "", err
		}
		start.QuestionID = request.RegenerationID
		input, view, err := currentAdhocInputWithView(start, resolved, frozen, toolkitGuardrails, nil, "", // #870: see currentApplicationInput's regeneration call site
			// #946: project context is NOT a per-turn recall like memories —
			// it is standing project configuration, so a resumed or
			// regenerated turn in the same project must carry the same
			// context the original start carried. Read here rather than
			// passed "" (projectcontext.go's header).
			service.resolveCurrentProjectContextText(ctx, request.ProjectID))
		if err != nil {
			return nil, nil, "", err
		}
		input.ContextSettings = contextSettings
		input.IsRegenerate = true
		input.CurrentMessageId = regeneratedQuestionID(target)
		turn.ContextView = newContextViewRecord(target.TargetParticipantID, "", view, input)
		return input, turn, executiondomain.AgentAdhocCapability, nil
	default:
		return nil, nil, "", errors.New("unsupported current regeneration kind")
	}
}

// regeneratedQuestionID is the question a regeneration asks again, for the
// worker to tag with its short id (issue 1903), as a fresh turn's
// currentMessageID is: the stored question's real uuid, not the
// regeneration's own id. Without it the worker stores the question untagged
// and, with sub-agents bound, re-seeds the reader's session on the next turn.
// A later addressed agent's answer reuses the person's question, which is in
// its history already: none, as on its first run.
func regeneratedQuestionID(target CurrentRegenerationTarget) *string {
	if !target.QuestionIsOwn {
		return nil
	}
	id := target.QuestionID
	return &id
}

// narrowRowID converts a domain id (int64) to the int32 the freeze request and
// the sqlc params use, refusing anything the target type cannot hold.
//
// Go's int64->int32 conversion is a SILENT TRUNCATION and these ids address
// rows: 4294967300 becomes 4, so an out-of-range id would not fail — it would
// freeze a version against a DIFFERENT, valid project. The columns are Postgres
// `integer`, so a value above MaxInt32 cannot denote a real row and refusing is
// the only correct answer.
//
// The API boundary (positiveCanonicalID) already bounds ids on the way in; this
// is defence in depth at the point of narrowing, and unlike the boundary check
// it is local enough for CodeQL's dataflow to see
// (go/incorrect-integer-conversion).
func narrowRowID(value int64) (int32, bool) {
	if value < 0 || value > math.MaxInt32 {
		return 0, false
	}
	return int32(value), true
}
