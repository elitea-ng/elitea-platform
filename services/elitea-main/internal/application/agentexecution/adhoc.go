package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"maps"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextview"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
)

// CurrentAdhocTurn is the immutable current-chat side of one durable ad-hoc
// execution admission. The repository rechecks the conversation, actor and
// dummy responder while inserting the current chat rows and runtime outbox in
// one transaction.
type CurrentAdhocTurn struct {
	ProjectID           objectids.ProjectID
	ActorUserID         objectids.UserID
	ConversationUUID    string
	TargetParticipantID objectids.ParticipantID
	QuestionID          string
	QuestionItemID      string
	ResponseMessageID   string
	QuestionMeta        json.RawMessage
	UserInput           string
	// Attachments are the `attachment_message` items written onto the QUESTION
	// group in the same transaction (#606). Empty for a turn with no files.
	Attachments []CurrentTurnAttachment
	// ContextView is the view the turn's input carries (issue 1669).
	ContextView *ContextViewRecord
}

func (turn CurrentAdhocTurn) Validate() error {
	if !turn.ProjectID.Valid() || !turn.ActorUserID.Valid() || turn.TargetParticipantID.IsZero() ||
		!validUUID(turn.ConversationUUID) || !validUUID(turn.QuestionID) ||
		!validUUID(turn.QuestionItemID) || !validUUID(turn.ResponseMessageID) ||
		!validCurrentAgentText(turn.UserInput, maxCurrentAgentUserInputBytes) ||
		!validJSONObject(turn.QuestionMeta) ||
		!validCurrentTurnAttachments(turn.Attachments) {
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func (turn *CurrentAdhocTurn) Clone() *CurrentAdhocTurn {
	if turn == nil {
		return nil
	}
	clone := *turn
	clone.QuestionMeta = bytes.Clone(turn.QuestionMeta)
	clone.Attachments = cloneCurrentTurnAttachments(turn.Attachments)
	clone.ContextView = turn.ContextView.Clone()
	return &clone
}

type CurrentAdhocTarget struct {
	TargetParticipantID objectids.ParticipantID
	LLMSettings         json.RawMessage
	Instructions        string
	Tools               json.RawMessage
	ChatHistory         json.RawMessage
	// ChatHistoryRefs names each ChatHistory entry, in order (ADR-0050
	// decision 9c).
	ChatHistoryRefs  []ChatHistoryRef
	ConversationMeta json.RawMessage
	OriginalSource   *scope.SourceReference
	// ParticipantJoinedAt is when the reader joined (#1902), as in
	// CurrentApplicationTarget.
	ParticipantJoinedAt string
	// CloudWorkspace: the conversation is a desktop Local work thread
	// handed off to the cloud executor (CLOUD_IDLE). Its turn has the
	// workspace tools, so an unattended grant may name workspace/git_push
	// and workspace/open_pull_request (ADR-0045).
	CloudWorkspace bool
}

type CurrentAdhocResolver interface {
	ResolveCurrentAdhoc(
		context.Context,
		CurrentAdhocStartRequest,
	) (CurrentAdhocTarget, error)
}

type CurrentAdhocStartRequest struct {
	ProjectID           objectids.ProjectID
	ActorUserID         objectids.UserID
	ConversationUUID    string
	TargetParticipantID objectids.ParticipantID
	QuestionID          string
	UserInput           string
	InteractionUUID     string
	LLMSettings         json.RawMessage
	MCPTokens           json.RawMessage
	// TimeZone is the IANA zone of the person's device (issue 4932); see
	// CurrentApplicationStartRequest.TimeZone.
	TimeZone string
	// ProjectSkillIDs are the project skills this message picked (`~name`,
	// `/skill`, the conversation's pins): read and frozen by the service under
	// the caller's visibility, applied to this turn through the worker's
	// skill loading, exactly as on an agent turn (ADR-0050 amendment 1).
	ProjectSkillIDs []objectids.SkillID
	// Attachments carries `payload.attachments` from the start body: the
	// files the composer uploaded before sending, already split into
	// (bucket, name) by the route. #606.
	Attachments []CurrentTurnAttachmentRef
	// TriggerOrigin is how this run started (shared 0140), as on
	// CurrentApplicationStartRequest: empty for the chat composer, `api` for
	// a programmatic client.
	TriggerOrigin executiondomain.TriggerOrigin
	// MentionedUserIDs and MentionsEveryone are the message's `@` mentions,
	// exactly as on CurrentApplicationStartRequest (#977). A model chat used
	// to drop them silently: the route parsed the list and never passed it
	// on, so a colleague tagged in a model chat was never told.
	MentionedUserIDs []objectids.UserID
	MentionsEveryone bool
	// Unattended and UnattendedContinuation are as on
	// CurrentApplicationStartRequest (ADR-0045).
	Unattended             *unattended.Request
	UnattendedContinuation *UnattendedContinuation
	// HandoffCompletion and ThreadRun are as on
	// CurrentApplicationStartRequest.
	HandoffCompletion *HandoffCompletion
	ThreadRun         *ThreadRun
	// OrchestratorEnabled activates unpinned Orchestrator mode on the
	// conversation's dummy responder.
	OrchestratorEnabled bool
	// OrchestratorExplicitlyDisabled selects raw plain-LLM adhoc execution
	// even if floor.policy is "orchestrator".
	OrchestratorExplicitlyDisabled bool
	// DiscoveryMode is the installation's release guard (ADR-0080). The start
	// service fills it in; callers leave it empty, which is legacy.
	DiscoveryMode chatdiscovery.Mode
}

// mentionRequest is the part of an ad-hoc start the mention notifier reads,
// in the shape notifyMentionedUsers already takes.
func (request CurrentAdhocStartRequest) mentionRequest() CurrentApplicationStartRequest {
	return CurrentApplicationStartRequest{
		ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
		ConversationUUID: request.ConversationUUID, QuestionID: request.QuestionID,
		MentionedUserIDs: request.MentionedUserIDs, MentionsEveryone: request.MentionsEveryone,
	}
}

func (request CurrentAdhocStartRequest) Validate() error {
	if !request.ProjectID.Valid() || !request.ActorUserID.Valid() ||
		(request.OrchestratorEnabled && request.OrchestratorExplicitlyDisabled) ||
		request.automatedOrchestratorRefused() ||
		!request.TriggerOrigin.Valid() ||
		!validUUID(request.ConversationUUID) || !validUUID(request.QuestionID) ||
		!validCurrentAgentText(request.UserInput, maxCurrentAgentUserInputBytes) ||
		(request.InteractionUUID != "" && !validUUID(request.InteractionUUID)) ||
		!validJSONObject(request.LLMSettings) || !validCurrentMCPTokens(request.MCPTokens) ||
		!validProjectSkillIDs(request.ProjectSkillIDs) ||
		!request.ThreadRun.valid(request.TriggerOrigin) {
		return ErrInvalidCurrentAgentStart
	}
	return nil
}

func (service *CurrentApplicationStartService) StartCurrentAdhoc(
	ctx context.Context,
	request CurrentAdhocStartRequest,
) (CurrentApplicationStartOutcome, error) {
	outcome, err := service.startCurrentAdhoc(ctx, request)
	if err != nil {
		logExecutionFault(ctx, faults.ExecutionLaunchFailed, err,
			slog.String("operation", "Admitting adhoc model execution turn"),
			slog.String("project_id", request.ProjectID.String()),
			slog.String("conversation_uuid", request.ConversationUUID),
			slog.String("target_participant_id", request.TargetParticipantID.String()),
			slog.String("question_id", request.QuestionID),
		)
	}
	return outcome, err
}

func (service *CurrentApplicationStartService) startCurrentAdhoc(
	ctx context.Context,
	request CurrentAdhocStartRequest,
) (CurrentApplicationStartOutcome, error) {
	if request.OrchestratorEnabled {
		// Read only for a turn that asks for discovery: a plain model chat
		// pays no read.
		request.DiscoveryMode = service.discoveryMode(ctx)
	}
	if err := request.Validate(); err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	if service.adhocResolver == nil {
		return CurrentApplicationStartOutcome{}, UnsupportedStartRefused(RefusalAdhocUnavailable)
	}
	if request.TargetParticipantID.IsZero() && request.OrchestratorEnabled {
		lead, leadErr := service.adhocLead(ctx, request)
		if leadErr != nil {
			return CurrentApplicationStartOutcome{}, fmt.Errorf("read the conversation floor: %w", leadErr)
		}
		if lead.Valid() {
			return service.StartCurrentApplication(ctx, request.leadStart(lead))
		}
	}
	if request.OrchestratorEnabled && service.discoveryOff(ctx, request.ProjectID) {
		// Switched off for the installation: the field the client sent (or the
		// route's default) cannot turn it back on. The turn answers as a plain
		// model chat.
		request.OrchestratorEnabled = false
		request.OrchestratorExplicitlyDisabled = true
	}
	target, err := service.adhocResolver.ResolveCurrentAdhoc(ctx, request)
	if errors.Is(err, ErrAgentTargetRequired) {
		// Several agents and no target: under a lead the lead answers
		// (issue 3049); under floor.policy == "orchestrator" the unpinned
		// orchestrator answers. Read only here, so a plain model chat pays
		// no floor read and cannot fail on one.
		lead, leadErr := service.adhocLead(ctx, request)
		if leadErr != nil {
			return CurrentApplicationStartOutcome{}, fmt.Errorf("read the conversation floor: %w", leadErr)
		}
		if lead.Valid() {
			return service.StartCurrentApplication(ctx, request.leadStart(lead))
		}
		if !request.OrchestratorExplicitlyDisabled {
			orch, orchErr := service.isOrchestratorFloor(ctx, request)
			if orchErr != nil {
				return CurrentApplicationStartOutcome{}, fmt.Errorf("read the conversation floor: %w", orchErr)
			}
			if orch {
				if service.discoveryOff(ctx, request.ProjectID) {
					// The floor policy asks for the Orchestrator and discovery is
					// switched off: answer as a plain model chat.
					request.OrchestratorExplicitlyDisabled = true
				} else {
					request.OrchestratorEnabled = true
				}
				target, err = service.adhocResolver.ResolveCurrentAdhoc(ctx, request)
			}
		}
	}
	if err != nil {
		return CurrentApplicationStartOutcome{}, fmt.Errorf("resolve current ad-hoc target: %w", err)
	}
	if target.TargetParticipantID.IsZero() ||
		!validJSONObject(target.LLMSettings) || !validJSONArray(target.Tools) ||
		!validJSONArray(target.ChatHistory) || !validJSONObject(target.ConversationMeta) {
		return CurrentApplicationStartOutcome{}, UnsupportedStartRefused(RefusalTargetInvalid)
	}
	// Project skills the message picked: read here, by id, under the
	// caller's visibility; a pick the caller cannot read refuses the turn.
	picks, catalogueAllowed, err := service.resolveTurnSkills(ctx, request.ProjectID, request.ActorUserID, request.ConversationUUID, request.ProjectSkillIDs)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	skills, err := projectAdhocSkills(request.UserInput, picks)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	snapshot, err := currentAdhocSnapshot(request.LLMSettings, target)
	if err != nil {
		return CurrentApplicationStartOutcome{}, fmt.Errorf("build current ad-hoc snapshot: %w", err)
	}
	if err = service.captureAdhocSource(ctx, request.ProjectID, request.ActorUserID, &target, snapshot); err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	// Orchestrator core tools (`ask_user`, `run_code`, skills package)
	// and ephemeral subagents are bound directly without requiring `+ -> Modules`;
	// `planner`, `image_generation`, `swarm`, `elitea_core`/`elitea_builder`, and external
	// MCPs/toolkits remain opt-in under Modules (`conversation.meta.internal_tools`).
	frozen, contextSettings, err := service.freezeVersionWithContext(
		ctx,
		CurrentApplicationVersionFreezeRequest{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			VersionDetails: snapshot,
			InternalTools:  currentAdhocConversationInternalTools(target.ConversationMeta),
		},
		request.ConversationUUID,
		objectids.ApplicationID{},
	)
	if err != nil {
		return CurrentApplicationStartOutcome{}, fmt.Errorf("freeze current ad-hoc snapshot: %w", err)
	}
	toolkitGuardrails, err := service.resolveToolkitGuardrails(ctx)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	attachments, err := currentTurnAttachmentsWithImages(
		ctx,
		request.ProjectID,
		service.attachmentImages,
		request.QuestionID,
		request.ConversationUUID,
		request.Attachments,
	)
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	// #870: same recall the application start path performs — see
	// StartCurrentApplication's own comment.
	memoryRecall := service.resolveCurrentMemoryRecall(
		ctx, request.ProjectID, request.ActorUserID,
		currentMemoryRecallUserInputText(request.UserInput),
	)
	// #946: same project-context read the application start path performs —
	// see StartCurrentApplication's own comment and projectcontext.go's
	// header. An adhoc turn runs in a project too, and the admission gate this
	// replaced refused ResolveCurrentAdhocTurn exactly as it refused the
	// selected-application path.
	projectContextText := service.resolveCurrentProjectContextText(ctx, request.ProjectID)
	// The worker reads the de-sigiled text; the stored question keeps what the
	// person typed (skills.go projectAdhocSkills).
	inputRequest := request
	inputRequest.UserInput = skills.userInput
	input, view, err := currentAdhocInputWithView(
		inputRequest, target, frozen, toolkitGuardrails, attachments, memoryRecall.Text,
		projectContextText,
	)
	if err != nil {
		return CurrentApplicationStartOutcome{}, fmt.Errorf("build current ad-hoc execution input: %w", err)
	}
	if request.OrchestratorEnabled {
		orchConfig, orchErr := service.buildOrchestratorConfig(ctx, request, catalogueAllowed)
		if orchErr != nil {
			return CurrentApplicationStartOutcome{}, fmt.Errorf("build orchestrator config: %w", orchErr)
		}
		service.setDiscoveryFloor(ctx, orchConfig)
		input.OrchestratorConfig = orchConfig
		// Nothing to find: the turn is a plain model chat.
		request.OrchestratorEnabled = orchConfig != nil
	}
	if err := service.floorAttachedToolkits(ctx, request.ProjectID, request.ConversationUUID, input); err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	input.AttachedSkills = skills.attached
	input.InvokedSkills, input.AppliedSkills = skills.invoked, skills.applied
	input.SkillItems = skills.items
	// ADR-0050 amendment 3: a model chat and the unpinned Orchestrator get the
	// skill catalogue under the conversation's setting only (decisions 3 and
	// 6); a model chat has no version setting.
	if catalogueAllowed && (!request.OrchestratorEnabled || orchestratorSkillsAllowed(ctx, request.ActorUserID)) {
		if err = service.addSkillCatalogue(ctx, request.ProjectID, request.ActorUserID, input); err != nil {
			return CurrentApplicationStartOutcome{}, err
		}
	}
	input.ContextSettings = contextSettings
	// #1831: this turn writes its question under QuestionID.
	questionMessageID := request.QuestionID
	input.CurrentMessageId = &questionMessageID
	questionItemID := currentTurnUUID(request.QuestionID, "question-item")
	responseMessageID := currentTurnUUID(request.QuestionID, "response-message")
	questionMeta := request.ThreadRun.questionMeta(
		currentQuestionMeta(request.InteractionUUID, request.MentionedUserIDs, request.MentionsEveryone))
	grant, chain, err := service.admitUnattended(ctx, unattendedTarget{
		request: request.Unattended, continuation: request.UnattendedContinuation,
		capabilityID: executiondomain.AgentAdhocCapability, input: input,
		projectID: request.ProjectID, actorUserID: request.ActorUserID,
		conversationUUID: request.ConversationUUID, grantKey: request.QuestionID,
		responseMessageID: responseMessageID, questionID: request.QuestionID,
		triggerOrigin: request.TriggerOrigin, cloudWorkspace: target.CloudWorkspace,
		start: &unattended.CloudStart{
			Contract: CloudStartContractAdhoc, ParticipantID: request.TargetParticipantID,
			LLMSettings: bytes.Clone(request.LLMSettings),
		},
	})
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	input.UnattendedGrant = grant
	if request.UnattendedContinuation != nil {
		questionMeta = markContinuedAutomatically(questionMeta)
	}
	projectID := request.ProjectID.String()
	actorID := request.ActorUserID.String()
	outcome, err := service.admissions.Submit(ctx, SubmitRequest{
		Unattended: chain,
		Identity: executionapp.AdmissionIdentity{
			TenantID: projectID, ResourceProjectID: projectID,
			ProjectionProjectID: projectID, ActorID: actorID,
		},
		IdempotencyKey: request.QuestionID, CapabilityID: executiondomain.AgentAdhocCapability,
		ClientStreamID: request.ConversationUUID, ClientMessageID: responseMessageID,
		SIOEvent: "chat_predict", Input: input,
		TriggerOrigin:     request.TriggerOrigin,
		HandoffCompletion: request.HandoffCompletion.Clone(),
		CloudThread:       target.CloudWorkspace,
		RunPolicy:         request.ThreadRun.snapshot(request.ProjectID, request.ConversationUUID, request.TriggerOrigin),
		CurrentAdhocTurn: &CurrentAdhocTurn{
			ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
			ConversationUUID: request.ConversationUUID, TargetParticipantID: target.TargetParticipantID,
			QuestionID: request.QuestionID, QuestionItemID: questionItemID,
			ResponseMessageID: responseMessageID, QuestionMeta: questionMeta,
			UserInput: request.UserInput, Attachments: attachments,
			ContextView: newContextViewRecord(target.TargetParticipantID, "", view, input),
		},
	})
	if err != nil {
		return CurrentApplicationStartOutcome{}, err
	}
	// Best-effort, AFTER admission — see recordCurrentMemoryUsage's own
	// comment for why this never affects the turn's outcome.
	service.recordCurrentMemoryUsage(ctx, request.ProjectID, responseMessageID, memoryRecall)
	// #977 for a model chat, best effort and after admission exactly as the
	// application path does it. Only a NEW admission notifies: a replay of
	// the same question_id (a client retrying a lost response) is the same
	// message, and telling its audience twice is noise.
	if outcome.Created {
		service.notifyMentionedUsers(ctx, request.mentionRequest())
	}
	service.beginRunBrief(ctx, chain, outcome.ExecutionID, request.UserInput)
	logExecutionAction(withExecutionSupportRef(ctx, outcome.ExecutionID),
		"Admitting adhoc model execution turn",
		slog.String("project_id", request.ProjectID.String()),
		slog.String("conversation_uuid", request.ConversationUUID),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", responseMessageID),
		slog.String("trigger_origin", string(request.TriggerOrigin)),
		slog.Bool("created", outcome.Created),
	)
	return CurrentApplicationStartOutcome{
		ExecutionID: outcome.ExecutionID, CommandID: outcome.CommandID,
		ResponseMessageID: responseMessageID, Created: outcome.Created,
	}, nil
}

func currentAdhocSnapshot(
	override json.RawMessage,
	target CurrentAdhocTarget,
) (json.RawMessage, error) {
	var rawBase, rawOverride map[string]any
	if err := decodeCurrentJSON(target.LLMSettings, &rawBase); err != nil || rawBase == nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	if err := decodeCurrentJSON(override, &rawOverride); err != nil || rawOverride == nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	overrideModel, hasOverrideModel := rawOverride["model_name"].(string)
	overrideSuppliesValidModel := hasOverrideModel && overrideModel != ""
	baseModel, _ := rawBase["model_name"].(string)
	_, overrideSetsProject := rawOverride["model_project_id"]

	// Merge override onto dummy BEFORE validating so explicit nil values clear
	// conflicting temperature/reasoning_effort keys stuck on dummy, and stale
	// dummy fields do not block a turn whose override supplies a valid model.
	merged := make(map[string]any, len(rawBase))
	maps.Copy(merged, rawBase)
	fromOverride := make(map[string]bool, len(rawOverride))
	if overrideSuppliesValidModel && overrideModel != baseModel {
		delete(merged, "temperature")
		delete(merged, "reasoning_effort")
		if !overrideSetsProject {
			delete(merged, "model_project_id")
		}
	}
	for key, value := range rawOverride {
		fromOverride[key] = true
		if value == nil {
			delete(merged, key)
			continue
		}
		merged[key] = value
	}

	base, err := validateAdhocLLMSettingsMap(merged, fromOverride, overrideSuppliesValidModel)
	if err != nil {
		return nil, err
	}
	if model, _ := base["model_name"].(string); model == "" {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	// A chat with no agent thinks by the auto policy unless the chat chose a
	// setting (ADR-0038 decision 1). Model resolution removes the value for a
	// model that does not reason, as it removes any other setting there.
	if _, chosen := base["reasoning_effort"]; !chosen {
		base["reasoning_effort"] = configurationapp.ReasoningEffortAuto
	}
	var tools []any
	if err := decodeCurrentJSON(target.Tools, &tools); err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	var meta map[string]any
	if err := decodeCurrentJSON(target.ConversationMeta, &meta); err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidContextPolicy)
	}
	encoded, err := json.Marshal(map[string]any{
		"meta":         meta,
		"llm_settings": base,
		"tools":        tools,
	})
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	return encoded, nil
}

func currentAdhocLLMSettings(source json.RawMessage) (map[string]any, error) {
	var decoded map[string]any
	if err := decodeCurrentJSON(source, &decoded); err != nil || decoded == nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	return validateAdhocLLMSettingsMap(decoded, nil, false)
}

func validateAdhocLLMSettingsMap(
	decoded map[string]any,
	fromOverride map[string]bool,
	tolerateStaleBase bool,
) (map[string]any, error) {
	result := make(map[string]any, len(decoded))
	for key, value := range decoded {
		if value == nil {
			continue
		}
		normalized, valid := validateAdhocLLMSettingField(key, value)
		if !valid {
			if tolerateStaleBase && !fromOverride[key] && key != "model_name" {
				// Drop stale/invalid legacy fields originating only from the
				// persisted dummy participant when the turn override selects
				// a valid model.
				continue
			}
			return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
		}
		if normalized != nil {
			result[key] = normalized
		}
	}
	return result, nil
}

func validateAdhocLLMSettingField(key string, value any) (any, bool) {
	switch key {
	case "model_name":
		model, ok := value.(string)
		if !ok || model == "" || len(model) > 256 || strings.ContainsAny(model, "\x00\r\n") {
			return nil, false
		}
		return model, true
	case "model_project_id":
		project, ok := jsonAnyID[objectids.ProjectID](value)
		if !ok {
			return nil, false
		}
		return project.String(), true
	case "max_tokens":
		integer, ok := currentAgentJSONInteger(value)
		if !ok || integer == 0 || integer < -1 || integer > math.MaxInt32 {
			return nil, false
		}
		return integer, true
	case "temperature":
		number, ok := value.(json.Number)
		if !ok {
			return nil, false
		}
		parsed, err := number.Float64()
		if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
			return nil, false
		}
		return number, true
	case "reasoning_effort":
		effort, ok := value.(string)
		if !ok {
			return nil, false
		}
		// ADR-0038 decision 1: auto, off, low, medium or high; the
		// stored none reads as off.
		canonical, known := configurationapp.CanonicalReasoningEffort(effort)
		if !known {
			return nil, false
		}
		return canonical, true
	default:
		return nil, true
	}
}

// attachments: see currentApplicationInput's note on why the regenerate and
// resume paths pass nil.
func currentAdhocInput(
	request CurrentAdhocStartRequest,
	target CurrentAdhocTarget,
	frozen json.RawMessage,
	toolkitGuardrails json.RawMessage,
	attachments []CurrentTurnAttachment,
	memoryText string,
	projectContextText string,
) (*runtimev1.AgentExecutionInputV1, error) {
	input, _, err := currentAdhocInputWithView(request, target, frozen, toolkitGuardrails, attachments, memoryText, projectContextText)
	return input, err
}

// currentAdhocInputWithView also returns the reader's view, which the turn
// records (issue 1669).
func currentAdhocInputWithView(
	request CurrentAdhocStartRequest,
	target CurrentAdhocTarget,
	frozen json.RawMessage,
	toolkitGuardrails json.RawMessage,
	attachments []CurrentTurnAttachment,
	memoryText string,
	projectContextText string,
) (*runtimev1.AgentExecutionInputV1, ReaderView, error) {
	var snapshot map[string]any
	if err := decodeCurrentJSON(frozen, &snapshot); err != nil {
		return nil, ReaderView{}, err
	}
	settings, ok := snapshot["llm_settings"].(map[string]any)
	if !ok || settings == nil {
		return nil, ReaderView{}, UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	tools, ok := snapshot["tools"].([]any)
	if !ok {
		return nil, ReaderView{}, UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	llm, err := currentAdhocRuntimeLLM(settings)
	if err != nil {
		return nil, ReaderView{}, err
	}
	toolsJSON, err := json.Marshal(tools)
	if err != nil {
		return nil, ReaderView{}, UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	// #870: appended in the SAME position ResolveCurrentAdhocTurn's own SQL
	// already uses for `default_instructions` (agent_chat.sql) — see
	// appendCurrentInstructionsMemories's own comment.
	instructions := appendCurrentInstructionsMemories(target.Instructions, memoryText)
	// #946: and then the project's standing context, in the same position.
	if !hasFrozenProjectContext(frozen) {
		instructions = appendCurrentInstructionsProjectContext(instructions, projectContextText)
	}
	// #3745: with no builder module selected the model has no tool to create
	// anything, so it is told so rather than left to invent a result.
	instructions = appendCurrentInstructionsMemories(instructions, builderNoticeFor(target.ConversationMeta, tools))
	applicationFields := map[string]any{
		"instructions": instructions,
		runClockMember: runClockInput(request.TimeZone),
	}
	if target.OriginalSource != nil {
		if target.OriginalSource.Validate() != nil {
			return nil, ReaderView{}, UnsupportedStartRefused(RefusalSourceRefused)
		}
		applicationFields["source_definition"] = target.OriginalSource
	}
	application, err := json.Marshal(applicationFields)
	if err != nil {
		return nil, ReaderView{}, UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	userInput, err := json.Marshal(request.UserInput)
	if err != nil {
		return nil, ReaderView{}, ErrInvalidCurrentAgentStart
	}
	persona, stepsLimit, err := currentAdhocConversationOptions(target.ConversationMeta)
	if err != nil {
		return nil, ReaderView{}, err
	}
	internalTools, err := currentAdhocRuntimeInternalTools(target.ConversationMeta)
	if err != nil {
		return nil, ReaderView{}, err
	}
	projectContext, err := currentFrozenProjectContext(snapshot)
	if err != nil {
		return nil, ReaderView{}, err
	}
	modelContextLimits, err := currentFrozenModelContextLimits(snapshot)
	if err != nil {
		return nil, ReaderView{}, err
	}
	modelReasoning, err := currentFrozenModelReasoning(snapshot)
	if err != nil {
		return nil, ReaderView{}, err
	}
	summaryModel, err := currentFrozenSummaryModel(snapshot)
	if err != nil {
		return nil, ReaderView{}, err
	}
	subagentPolicy, err := currentFrozenSubagentPolicy(snapshot)
	if err != nil {
		return nil, ReaderView{}, err
	}
	// ADR-0050 decision 9 (issue 1609): a model participant has no version,
	// so its view is the default one (every visible message, side talk only
	// when it is a party).
	view, err := BuildReaderView(contextview.Default, target.ChatHistory, target.ChatHistoryRefs)
	if err != nil {
		return nil, ReaderView{}, UnsupportedStartRefused(RefusalHistoryInvalid)
	}
	threadID := request.ConversationUUID
	conversationID := request.ConversationUUID
	executionGeneration := request.QuestionID
	input := &runtimev1.AgentExecutionInputV1{
		SchemaRevision:     "elitea.runtime.agent-execution-input.v1",
		ProjectContext:     projectContext,
		ModelContextLimits: modelContextLimits,
		ModelReasoning:     modelReasoning,
		SummaryModel:       summaryModel,
		SubagentPolicy:     subagentPolicy,
		Llm:                llm, ChatHistory: view.History, UserInput: userInput,
		ChatHistoryRefs: chatHistoryRefsInput(view.Refs),
		ThreadId:        &threadID, Tools: toolsJSON, Application: application,
		InternalTools: internalTools, McpTokens: currentMCPTokens(request.MCPTokens),
		IgnoredMcpServers: []byte(`[]`), UserDeclinedMcpServers: []byte(`[]`),
		HitlDecisions: []byte(`[]`), ExecutionGeneration: &executionGeneration,
		Meta: []byte(`{}`), ConversationId: &conversationID, Persona: persona,
		ContextSettings: []byte(`{}`), InvokedSkills: []byte(`[]`),
		AppliedSkills: []byte(`[]`), AttachedSkills: []byte(`[]`),
		InputAttachments:       currentTurnInputAttachments(attachments, attachmentAuthorMarks{Record: request.QuestionID, AuthorIsActor: true}),
		ParallelReconcile:      []byte(`null`),
		ParallelTerminalErrors: []byte(`[]`),
		NextInputSuggestion:    noNextInputSuggestion(),
		ToolkitGuardrails:      bytes.Clone(toolkitGuardrails),
	}
	if stepsLimit != nil {
		input.StepsLimit = stepsLimit
	}
	input.ContextView = contextViewInput(view.Settings, target.ParticipantJoinedAt, modelContextLimits, input.ChatHistory, input.ChatHistoryRefs)
	return input, view, nil
}

func currentAdhocConversationInternalTools(meta json.RawMessage) json.RawMessage {
	var decoded struct {
		InternalTools json.RawMessage `json:"internal_tools"`
	}
	if !validJSONObject(meta) || json.Unmarshal(meta, &decoded) != nil {
		return nil
	}
	return decoded.InternalTools
}

func currentAdhocRuntimeInternalTools(meta json.RawMessage) ([]byte, error) {
	var decoded struct {
		InternalTools json.RawMessage `json:"internal_tools"`
	}
	if !validJSONObject(meta) || json.Unmarshal(meta, &decoded) != nil {
		return nil, UnsupportedStartRefused(RefusalInternalToolsInvalid)
	}
	if len(decoded.InternalTools) == 0 {
		return []byte(`[]`), nil
	}
	return currentRuntimeInternalTools(decoded.InternalTools)
}

func currentAdhocRuntimeLLM(settings map[string]any) ([]byte, error) {
	model, ok := settings["model_name"].(string)
	compatible, compatibleOK := settings["openai_compatible"].(bool)
	if !ok || model == "" || !compatibleOK {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	kwargs := map[string]any{
		"model": model, "stream": true, "openai_compatible": compatible,
	}
	for _, key := range []string{"model_project_id", "max_tokens", "max_tokens_auto", "reasoning_effort", "temperature"} {
		if value, exists := settings[key]; exists {
			kwargs[key] = value
		}
	}
	encoded, err := json.Marshal(map[string]any{"kwargs": kwargs})
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	return encoded, nil
}

func currentAdhocConversationOptions(source json.RawMessage) (string, *int32, error) {
	var meta map[string]any
	if err := decodeCurrentJSON(source, &meta); err != nil {
		return "", nil, UnsupportedStartRefused(RefusalInvalidContextPolicy)
	}
	persona := "generic"
	if value, exists := meta["persona"]; exists && value != nil {
		candidate, ok := value.(string)
		if !ok || !currentAdhocPersona(candidate) {
			return "", nil, UnsupportedStartRefused(RefusalInvalidContextPolicy)
		}
		persona = candidate
	}
	var stepsLimit *int32
	if value, exists := meta["steps_limit"]; exists && value != nil {
		parsed, ok := positiveCurrentAgentJSONInteger(value)
		// The same ceiling the application path enforces
		// (maxCurrentAgentStepLimit, start.go): forwarding a larger number
		// admits a turn the native runtime then refuses as invalid_profile —
		// a start that fails with no stated reason. The web UI clamps below
		// this, so only direct API writers can hit it.
		if !ok || parsed > maxCurrentAgentStepLimit {
			return "", nil, UnsupportedStartRefused(RefusalInvalidContextPolicy)
		}
		bounded := int32(parsed)
		stepsLimit = &bounded
	}
	return persona, stepsLimit, nil
}

func currentAdhocPersona(value string) bool {
	switch value {
	case "generic", "qa", "nerdy", "quirky", "cynical", "none", "bare":
		return true
	default:
		return false
	}
}

func decodeCurrentJSON(source []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return UnsupportedStartRefused(RefusalDocumentInvalid)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return UnsupportedStartRefused(RefusalDocumentInvalid)
	} else if !errors.Is(err, io.EOF) {
		return UnsupportedStartRefused(RefusalDocumentInvalid)
	}
	return nil
}
