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
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/unattendedwire"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/go-chi/chi/v5"
)

const (
	CurrentApplicationStartPath              = "/api/v2/elitea_core/messages/prompt_lib/{projectID}/{conversationID}"
	CurrentApplicationStartContract          = "agent.execute.application.v1"
	CurrentAdhocStartContract                = "agent.execute.adhoc.v1"
	CurrentOrchestratorStartContract         = "agent.execute.orchestrator.v1"
	CurrentRegenerationPath                  = "/api/v2/elitea_core/regenerate/prompt_lib/{projectID}/{responseMessageID}"
	CurrentRegenerationContract              = "agent.regenerate.v1"
	CurrentContinuationPath                  = "/api/v2/elitea_core/continue_predict/prompt_lib/{projectID}/{conversationID}"
	CurrentContinuationContract              = "agent.continue.hitl.v1"
	CurrentAuthorizationContinuationContract = "agent.continue.authorization.v1"
	CurrentOutputLimitContinuationContract   = "agent.continue.output-limit.v1"
	CurrentStaticContinuationContract        = "agent.continue.static.v1"
	CurrentApplicationStartMode              = auth.PermissionModeDefault
	CurrentApplicationStartPermission        = agentexecutionapp.ChatTurnPermission
	CurrentRegenerationPermission            = "models.chat.conversations.regenerate"
	maxCurrentApplicationStartBody           = int64(512 * 1024)
)

var ErrInvalidCurrentApplicationStartRoute = errors.New("invalid current application-start route dependencies")

type StartUseCase interface {
	StartCurrentApplication(
		context.Context,
		agentexecutionapp.CurrentApplicationStartRequest,
	) (agentexecutionapp.CurrentApplicationStartOutcome, error)
	StartCurrentAdhoc(
		context.Context,
		agentexecutionapp.CurrentAdhocStartRequest,
	) (agentexecutionapp.CurrentApplicationStartOutcome, error)
	// IsPeopleOnly decides whether a message is for people alone, on its
	// effective audience (members other than the sender, or @everyone).
	IsPeopleOnly(context.Context, agentexecutionapp.CurrentApplicationStartRequest) bool
	// PostPeopleMessage stores a message for people alone and starts no turn.
	PostPeopleMessage(
		context.Context,
		agentexecutionapp.CurrentApplicationStartRequest,
	) (agentexecutionapp.PostedMessage, error)
	RegenerateCurrentAgent(
		context.Context,
		agentexecutionapp.CurrentRegenerationRequest,
	) (agentexecutionapp.CurrentApplicationStartOutcome, error)
	ContinueCurrentAgent(
		context.Context,
		agentexecutionapp.CurrentContinuationRequest,
	) (agentexecutionapp.CurrentApplicationStartOutcome, error)
}

type CurrentApplicationStartRoute struct {
	handler http.Handler
}

// NoticeSettingsSource answers the organisation's blocked notice settings
// (platformconfig.SecurityNoticeReader). It never fails.
type NoticeSettingsSource interface {
	NoticeSettings(ctx context.Context) platformconfig.SecurityNoticeSettings
}

// StartRouteOption configures the start route.
type StartRouteOption func(*currentApplicationStartHandler)

// WithNoticeSettings sets where a refused start's blocked notice reads
// `reported` from (ADR-0058 E6.9). Left unset, the defaults: the default
// disclosure text is shown, so `reported` is true.
func WithNoticeSettings(source NoticeSettingsSource) StartRouteOption {
	return func(h *currentApplicationStartHandler) { h.notices = source }
}

func NewCurrentApplicationStartRoute(
	useCase StartUseCase,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
	options ...StartRouteOption,
) (*CurrentApplicationStartRoute, error) {
	if useCase == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, ErrInvalidCurrentApplicationStartRoute
	}
	handler := &currentApplicationStartHandler{useCase: useCase}
	for _, option := range options {
		if option != nil {
			option(handler)
		}
	}
	startEndpoint := http.Handler(http.HandlerFunc(handler.Start))
	startEndpoint = apimw.RequireResolvedPermissionsForProject(
		permissions,
		CurrentApplicationStartMode,
		func(request *http.Request) (string, bool) {
			projectID := chi.URLParam(request, "projectID")
			_, valid := positiveCanonicalID(projectID)
			return projectID, valid
		},
		CurrentApplicationStartPermission,
	)(startEndpoint)
	startEndpoint = apimw.Auth(authConfig)(startEndpoint)
	regenerateEndpoint := http.Handler(http.HandlerFunc(handler.Regenerate))
	regenerateEndpoint = apimw.RequireResolvedPermissionsForProject(
		permissions,
		CurrentApplicationStartMode,
		func(request *http.Request) (string, bool) {
			projectID := chi.URLParam(request, "projectID")
			_, valid := positiveCanonicalID(projectID)
			return projectID, valid
		},
		CurrentRegenerationPermission,
	)(regenerateEndpoint)
	regenerateEndpoint = apimw.Auth(authConfig)(regenerateEndpoint)
	continueEndpoint := http.Handler(http.HandlerFunc(handler.Continue))
	continueEndpoint = apimw.RequireResolvedPermissionsForProject(
		permissions,
		CurrentApplicationStartMode,
		func(request *http.Request) (string, bool) {
			projectID := chi.URLParam(request, "projectID")
			_, valid := positiveCanonicalID(projectID)
			return projectID, valid
		},
		CurrentApplicationStartPermission,
	)(continueEndpoint)
	continueEndpoint = apimw.Auth(authConfig)(continueEndpoint)
	router := chi.NewRouter()
	router.Method(http.MethodPost, CurrentApplicationStartPath, startEndpoint)
	router.Method(http.MethodPost, CurrentRegenerationPath, regenerateEndpoint)
	router.Method(http.MethodPost, CurrentContinuationPath, continueEndpoint)
	return &CurrentApplicationStartRoute{handler: router}, nil
}

func (route *CurrentApplicationStartRoute) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if route == nil || route.handler == nil {
		http.NotFound(writer, request)
		return
	}
	route.handler.ServeHTTP(writer, request)
}

type currentApplicationStartHandler struct {
	useCase StartUseCase
	notices NoticeSettingsSource
}

// noticeReported answers a blocked notice's `reported`.
func (handler *currentApplicationStartHandler) noticeReported(ctx context.Context) bool {
	if handler.notices == nil {
		return platformconfig.DefaultSecurityNoticeSettings().Reported
	}
	return handler.notices.NoticeSettings(ctx).Reported
}

// writeStartRequestError is the package's writeStartRequestError with the
// blocked notice of a start an active suspension refused (ADR-0058 E6.9,
// issue 2681): `blocked_notice` with kind suspended and `reported`, and
// nothing of which suspension (its scope and key stay in the body's own
// fields, as before).
func (handler *currentApplicationStartHandler) writeStartRequestError(writer http.ResponseWriter, request *http.Request, err error, attrs ...slog.Attr) {
	if suspended, found := safety.AsSuspended(err); found && request != nil {
		// The status the package writer answers (safety.HTTPRefusal), with
		// the same body plus the notice; that branch logs nothing either.
		status, _, _ := safety.HTTPRefusal(err)
		writeJSON(writer, status, suspended.BodyWithNotice(handler.noticeReported(request.Context())))
		return
	}
	writeStartRequestError(writer, request, err, attrs...)
}

// currentStartAttachment is one entry of `payload.attachments`, the shape the
// composer sends after uploading files (apps/elitea-web
// widgets/chat-box/ui/hooks/useChatBoxHandlers.helpers.ts:286-295, put inside
// `payload` by useChatBoxSend.ts:135). `filepath` is exactly what the upload
// endpoint returned. `name` is also sent and is deliberately IGNORED: it is
// the display basename, while the column's `name` must be the object key —
// the filepath's post-bucket remainder, conversation-uuid prefix included —
// or the stored bytes become unaddressable. See
// agentexecutionapp.ParseAttachmentFilepath. #606.
type currentStartAttachment struct {
	Filepath string `json:"filepath"`
	Name     string `json:"name"`
}

type currentApplicationStartBody struct {
	Payload struct {
		UserInput string `json:"user_input"`
		// #606: previously undeclared, so every attachment the client sent
		// was silently dropped by the decoder and no chat_messages_attachment
		// row was ever written. Distinct from AttachmentsInfo below, which is
		// a different, still-unported field kept only as a rejection gate.
		Attachments []currentStartAttachment `json:"attachments"`
		// Skills are the project skills the `~` menu picked (client contract
		// 1.19): `{source: "project", id}` and nothing else. The skill's text
		// is never accepted from the client; the server reads it by id.
		Skills json.RawMessage `json:"skills"`
	} `json:"payload"`
	ProjectID        objectids.ProjectID `json:"project_id"`
	ParticipantID    int64               `json:"participant_id"`
	ConversationUUID string              `json:"conversation_uuid"`
	QuestionID       string              `json:"question_id"`
	InteractionUUID  string              `json:"interaction_uuid"`
	AttachmentsInfo  json.RawMessage     `json:"attachments_info"`
	LLMSettings      json.RawMessage     `json:"llm_settings"`
	MCPTokens        json.RawMessage     `json:"mcp_tokens"`
	// The people this message TAGS (#977). Two spellings, and both are read:
	// the platform's own wire is snake_case, but the composer builds its
	// payload with `userIds` (`buildDefaultMessagePayload`,
	// `widgets/chat-box/ui/hooks/useChatBoxHandlers.helpers.ts`). While only
	// the snake_case field existed, the camelCase one the client actually
	// sends was not bound at all, so a mention was silently dropped rather
	// than refused — the user saw the tag render and nobody was told.
	//
	// Binding both here rather than renaming the client's key: the field is
	// read by one decoder and written by one builder today, but a released
	// client is not upgradable in step with a server, and a server that
	// accepts only the spelling of its own generation loses every mention
	// sent by the other one. `mentionedUserIDs` merges them.
	UserIDs      json.RawMessage `json:"user_ids"`
	UserIDsCamel json.RawMessage `json:"userIds"`
	// `true` when the composer resolved `@everyone` rather than named
	// individuals. The ids it sends alongside are then every member it could
	// see, which is a CLIENT's view of the project; the producer re-resolves
	// membership server-side instead (see `mentionAudience`).
	SendingToUser     bool `json:"isSendingToUser"`
	SendingToEveryone bool `json:"is_mentioning_everyone"`
	// ReleaseID runs one agent release of the participant's application
	// (ADR-0040 decision 2), published or withdrawn. Absent or zero runs
	// the participant's version.
	ReleaseID int64 `json:"release_id"`
	// Unattended is the person's unattended grant (ADR-0045, client
	// contract 1.30); absent for an attended run.
	Unattended *startUnattendedBody `json:"unattended"`
	// AddressedTo are the agents this message is for (ADR-0050 decision
	// 7c): at most 16 positive unique participant ids. Empty or absent: the
	// conversation's floor decides.
	AddressedTo []int64 `json:"addressed_to"`
	// Orchestrator controls whether an unpinned turn runs in autonomous
	// Orchestrator mode or plain ad-hoc model mode.
	Orchestrator *startOrchestratorBody `json:"orchestrator"`
}

type startOrchestratorBody struct {
	Enabled bool `json:"enabled"`
}

type currentRegenerationBody struct {
	Payload struct {
		UserInput       string          `json:"user_input"`
		LLMSettings     json.RawMessage `json:"llm_settings"`
		AttachmentsInfo json.RawMessage `json:"attachments_info"`
		MCPTokens       json.RawMessage `json:"mcp_tokens"`
		UserIDs         json.RawMessage `json:"user_ids"`
	} `json:"payload"`
	ProjectID        objectids.ProjectID `json:"project_id"`
	ParticipantID    int64               `json:"participant_id"`
	ConversationUUID string              `json:"conversation_uuid"`
	QuestionID       string              `json:"question_id"`
	MessageID        string              `json:"message_id"`
	StreamID         string              `json:"stream_id"`
	RegenerationID   string              `json:"regeneration_id"`
	UpdatedItems     json.RawMessage     `json:"updated_items"`
}

type currentContinuationBody struct {
	StaticDecisions        []agentexecutionapp.CurrentStaticLeafDecision `json:"static_decisions"`
	StaticPauseID          string                                        `json:"static_pause_id"`
	ProjectID              objectids.ProjectID                           `json:"project_id"`
	ConversationUUID       string                                        `json:"conversation_uuid"`
	MessageID              string                                        `json:"message_id"`
	ThreadID               string                                        `json:"thread_id"`
	HITLResume             bool                                          `json:"hitl_resume"`
	HITLAction             string                                        `json:"hitl_action"`
	HITLValue              json.RawMessage                               `json:"hitl_value"`
	HITLDecisions          json.RawMessage                               `json:"hitl_decisions"`
	MCPTokens              json.RawMessage                               `json:"mcp_tokens"`
	IgnoredMCPServers      json.RawMessage                               `json:"ignored_mcp_servers"`
	UserDeclinedMCPServers json.RawMessage                               `json:"user_declined_mcp_servers"`
	UserInput              string                                        `json:"user_input"`
	AuthorizationRequestID string                                        `json:"authorization_request_id"`
	AuthorizationAction    string                                        `json:"authorization_action"`
}

func (handler *currentApplicationStartHandler) Start(writer http.ResponseWriter, request *http.Request) {
	projectID, ok := positiveProjectID(chi.URLParam(request, "projectID"))
	contract := request.URL.Query().Get("execution_contract")
	if !ok || (contract != CurrentApplicationStartContract &&
		contract != CurrentAdhocStartContract &&
		contract != CurrentOrchestratorStartContract) {
		writeInvalidExecutionRequestFault(writer, request, nil)
		return
	}
	conversationID := chi.URLParam(request, "conversationID")
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeRequestFault(writer, request, http.StatusUnsupportedMediaType, faults.ApiInvalidRequest, err)
		return
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}
	actorUserID, ok := user.OwningUserID()
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}

	request.Body = http.MaxBytesReader(writer, request.Body, maxCurrentApplicationStartBody)
	var body currentApplicationStartBody
	decoder := json.NewDecoder(request.Body)
	if err := decoder.Decode(&body); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			writeRequestFault(writer, request, http.StatusRequestEntityTooLarge, faults.ApiInvalidRequest, err)
			return
		}
		writeInvalidExecutionRequestFault(writer, request, err)
		return
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeInvalidExecutionRequestFault(writer, request, err)
		return
	}
	if body.ProjectID != projectID || body.ConversationUUID != conversationID ||
		body.Payload.UserInput == "" || !emptyJSONArray(body.AttachmentsInfo) ||
		(!absentJSON(body.MCPTokens) && !currentJSONObject(body.MCPTokens)) {
		writeUnsupportedBecause(writer, []string{"the message is empty or does not match the conversation it was sent to"})
		return
	}
	// `user_ids` is no longer a parity gate: it is the mention list, and it is
	// PARSED rather than refused (#977). A malformed one is a 400 — the same
	// choice `parseStartAttachments` makes below and for the same reason: a
	// silently dropped mention produces an admitted turn whose sender believes
	// somebody was told.
	mentioned, ok := parseMentionedUserIDs(body.UserIDs, body.UserIDsCamel)
	if !ok {
		writeInvalidExecutionRequestFault(writer, request, nil)
		return
	}
	// A filepath that does not split into a non-empty bucket and a non-empty
	// name is malformed input, not an unsupported feature, so it is a 400 and
	// not the 422 the parity gates above return. Refusing the whole start
	// rather than dropping the offending entry is deliberate: a silently
	// dropped attachment produces an admitted turn the user believes carried
	// their file.
	attachments, ok := parseStartAttachments(body.Payload.Attachments)
	if !ok {
		writeInvalidExecutionRequestFault(writer, request, nil)
		return
	}

	// Project skills: an application turn or a model chat (a model chat takes
	// them since skills S2, ADR-0050 amendment 1), and only for a caller who
	// may read the project's skills.
	projectSkillIDs, ok := parseProjectSkillPicks(body.Payload.Skills)
	if !ok {
		if len(projectSkillIDs) > maxProjectSkillPicks {
			// Well-formed, but too many: the contract's 400, with the count
			// and what to remove instead of "invalid request" (#4090).
			writeJSON(writer, http.StatusBadRequest, map[string]string{
				"error":   "project_skills_limit",
				"message": skillCountMessage(&agentexecutionapp.SkillInvocationLimitError{Count: len(projectSkillIDs)}),
			})
			return
		}
		writeInvalidExecutionRequestFault(writer, request, nil)
		return
	}
	if len(projectSkillIDs) > 0 {
		if !callerMayReadProjectSkills(request, chi.URLParam(request, "projectID")) {
			writeJSON(writer, http.StatusForbidden, map[string]string{
				"error":   "project_skills_forbidden",
				"message": "You do not have permission to use this project's skills.",
			})
			return
		}
	}

	if !validStartAddressedTo(body.AddressedTo) {
		writeInvalidExecutionRequestFault(writer, request, nil)
		return
	}
	origin := startTriggerOrigin(user)
	// A message for people alone starts no turn (people_message.go). Decided
	// here, on the mentions and the addressed agents, before any participant
	// or contract rule: `participant_id` is what a client fills in for any
	// unaddressed message, so it cannot say an agent was addressed.
	peopleRequest := agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID: projectID, ActorUserID: actorUserID,
		ConversationUUID: conversationID,
		QuestionID:       body.QuestionID, UserInput: body.Payload.UserInput,
		InteractionUUID:  body.InteractionUUID,
		Attachments:      attachments,
		MentionedUserIDs: mentioned,
		MentionsEveryone: body.SendingToEveryone,
		TriggerOrigin:    origin,
		AddressedTo:      body.AddressedTo,
	}
	// A message whose only people are not really there (non-members, or its own
	// sender) is an ordinary message. A client that sent it as people-only names
	// no participant and no model, though, so there is nobody to run it: it is
	// stored rather than refused (422), and notifies nobody.
	noAnswerer := body.ParticipantID <= 0 && absentJSON(body.LLMSettings)
	if handler.useCase.IsPeopleOnly(request.Context(), peopleRequest) ||
		(noAnswerer && agentexecutionapp.HumanOrigin(origin) &&
			agentexecutionapp.PeopleOnly(mentioned, body.SendingToEveryone, body.AddressedTo)) {
		peopleRequest.AddressedTo = nil
		posted, err := handler.useCase.PostPeopleMessage(request.Context(), peopleRequest)
		if err != nil {
			slog.Error("people-only message post failed", "err", err)
			if errors.Is(err, agentexecutionapp.ErrPeopleMessagesUnavailable) {
				writeUnsupported(writer)
				return
			}
			handler.writeStartRequestError(writer, request, err)
			return
		}
		answer := map[string]any{
			"message_id":   posted.MessageID,
			"created":      posted.Created,
			"turn_started": false,
		}
		// The run inputs the message carried that no turn will read, so a client
		// can say that no agent was asked.
		if ignored := ignoredRunInputs(body.LLMSettings, body.MCPTokens, projectSkillIDs, body.Unattended != nil, body.ReleaseID); len(ignored) > 0 {
			answer["ignored"] = ignored
		}
		writeJSON(writer, http.StatusCreated, answer)
		return
	}
	var outcome agentexecutionapp.CurrentApplicationStartOutcome
	switch contract {
	case CurrentApplicationStartContract:
		if body.ParticipantID <= 0 || !absentJSON(body.LLMSettings) {
			writeUnsupportedBecause(writer, []string{"the message names no agent of this conversation to answer it"})
			return
		}
		if body.Orchestrator != nil {
			writeUnsupported(writer)
			return
		}
		outcome, err = handler.useCase.StartCurrentApplication(
			request.Context(),
			agentexecutionapp.CurrentApplicationStartRequest{
				MCPTokens: bytes.Clone(body.MCPTokens),
				ProjectID: projectID, ActorUserID: actorUserID,
				ConversationUUID: conversationID, TargetParticipantID: body.ParticipantID,
				QuestionID: body.QuestionID, UserInput: body.Payload.UserInput,
				InteractionUUID:  body.InteractionUUID,
				Attachments:      attachments,
				MentionedUserIDs: mentioned,
				MentionsEveryone: body.SendingToEveryone,
				TriggerOrigin:    origin,
				ProjectSkillIDs:  projectSkillIDs,
				ReleaseID:        body.ReleaseID,
				Unattended:       body.Unattended.request(),
				AddressedTo:      body.AddressedTo,
			},
		)
	case CurrentAdhocStartContract, CurrentOrchestratorStartContract:
		// A plain model chat has no floor (ADR-0050 decision 7c); unpinned
		// orchestrator turns only apply when addressed_to is empty.
		if body.ParticipantID < 0 || !currentJSONObject(body.LLMSettings) || body.ReleaseID != 0 ||
			len(body.AddressedTo) > 0 {
			writeUnsupported(writer)
			return
		}
		orchestratorEnabled := false
		orchestratorExplicitlyDisabled := false
		if contract == CurrentOrchestratorStartContract {
			orchestratorEnabled = body.Orchestrator == nil || body.Orchestrator.Enabled
			orchestratorExplicitlyDisabled = body.Orchestrator != nil && !body.Orchestrator.Enabled
		} else if body.Orchestrator != nil {
			orchestratorEnabled = body.Orchestrator.Enabled
			orchestratorExplicitlyDisabled = !body.Orchestrator.Enabled
		}
		outcome, err = handler.useCase.StartCurrentAdhoc(
			request.Context(),
			agentexecutionapp.CurrentAdhocStartRequest{
				MCPTokens: bytes.Clone(body.MCPTokens),
				ProjectID: projectID, ActorUserID: actorUserID,
				ConversationUUID: conversationID, TargetParticipantID: body.ParticipantID,
				QuestionID: body.QuestionID, UserInput: body.Payload.UserInput,
				InteractionUUID:                body.InteractionUUID,
				LLMSettings:                    bytes.Clone(body.LLMSettings),
				Attachments:                    attachments,
				MentionedUserIDs:               mentioned,
				MentionsEveryone:               body.SendingToEveryone,
				TriggerOrigin:                  origin,
				ProjectSkillIDs:                projectSkillIDs,
				Unattended:                     body.Unattended.request(),
				OrchestratorEnabled:            orchestratorEnabled,
				OrchestratorExplicitlyDisabled: orchestratorExplicitlyDisabled,
			},
		)
	}
	if err != nil {
		handler.writeStartRequestError(writer, request, err,
			slog.String("operation", "Rejected agent execution start request"),
			slog.String("contract", contract),
			slog.Int64("project_id", projectID.Int64()),
			slog.String("conversation_uuid", conversationID),
		)
		return
	}
	slog.InfoContext(request.Context(), "Accepted agent execution start request",
		slog.Int64("project_id", projectID.Int64()),
		slog.String("conversation_uuid", conversationID),
		slog.String("contract", contract),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", outcome.ResponseMessageID),
		slog.Bool("created", outcome.Created),
	)
	writeJSON(writer, http.StatusOK, map[string]any{
		"task_id":             outcome.ExecutionID,
		"execution_id":        outcome.ExecutionID,
		"command_id":          outcome.CommandID,
		"response_message_id": outcome.ResponseMessageID,
		"events_url":          "/api/v2/executions/" + strconv.FormatInt(projectID.Int64(), 10) + "/" + outcome.ExecutionID + "/events",
		"created":             outcome.Created,
	})
}

func (handler *currentApplicationStartHandler) Regenerate(writer http.ResponseWriter, request *http.Request) {
	projectID, ok := positiveProjectID(chi.URLParam(request, "projectID"))
	responseMessageID := chi.URLParam(request, "responseMessageID")
	if !ok || request.URL.Query().Get("execution_contract") != CurrentRegenerationContract {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
		return
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeRequestFault(writer, request, http.StatusUnsupportedMediaType, faults.ApiInvalidRequest, err)
		return
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}
	actorUserID, ok := user.OwningUserID()
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}

	request.Body = http.MaxBytesReader(writer, request.Body, maxCurrentApplicationStartBody)
	var body currentRegenerationBody
	decoder := json.NewDecoder(request.Body)
	if err := decoder.Decode(&body); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			writeRequestFault(writer, request, http.StatusRequestEntityTooLarge, faults.ApiInvalidRequest, err)
			return
		}
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err)
		return
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err)
		return
	}
	// `updated_items` is the EDITED question this regeneration runs from (issue
	// 980). `parseRegenerationEdit` is the whole of that contract — kept in one
	// function, beside the shape it parses, so this handler's own gate stays
	// the single boolean it has always been.
	edit, editOK := parseRegenerationEdit(body.UpdatedItems)
	if !editOK {
		writeUnsupported(writer)
		return
	}
	if body.ProjectID != projectID || body.ParticipantID < 0 ||
		body.MessageID != responseMessageID || body.StreamID != responseMessageID ||
		body.Payload.UserInput == "" ||
		!emptyJSONArray(body.Payload.AttachmentsInfo) ||
		(!absentJSON(body.Payload.MCPTokens) && !currentJSONObject(body.Payload.MCPTokens)) || !absentJSON(body.Payload.UserIDs) ||
		(!absentJSON(body.Payload.LLMSettings) && !currentJSONObject(body.Payload.LLMSettings)) {
		writeUnsupported(writer)
		return
	}
	llmSettings := body.Payload.LLMSettings
	if absentJSON(llmSettings) {
		llmSettings = json.RawMessage(`{}`)
	}
	outcome, err := handler.useCase.RegenerateCurrentAgent(
		request.Context(),
		agentexecutionapp.CurrentRegenerationRequest{
			MCPTokens: bytes.Clone(body.Payload.MCPTokens),
			ProjectID: projectID, ActorUserID: actorUserID,
			ConversationUUID: body.ConversationUUID, QuestionID: body.QuestionID,
			ResponseMessageID: responseMessageID, RegenerationID: body.RegenerationID,
			RequestedParticipantID: body.ParticipantID,
			LLMSettings:            bytes.Clone(llmSettings),
			EditedQuestion:         edit,
			TriggerOrigin:          startTriggerOrigin(user),
		},
	)
	if err != nil {
		handler.writeStartRequestError(writer, request, err,
			slog.String("operation", "Rejected agent execution regeneration request"),
			slog.Int64("project_id", projectID.Int64()),
			slog.String("response_message_id", responseMessageID),
		)
		return
	}
	slog.InfoContext(request.Context(), "Accepted agent execution regeneration request",
		slog.Int64("project_id", projectID.Int64()),
		slog.String("conversation_uuid", body.ConversationUUID),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", outcome.ResponseMessageID),
		slog.Bool("created", outcome.Created),
	)
	writeJSON(writer, http.StatusOK, map[string]any{
		"task_id": outcome.ExecutionID, "execution_id": outcome.ExecutionID,
		"command_id": outcome.CommandID, "response_message_id": outcome.ResponseMessageID,
		"events_url": "/api/v2/executions/" + strconv.FormatInt(projectID.Int64(), 10) + "/" + outcome.ExecutionID + "/events",
		"created":    outcome.Created,
	})
}

func (handler *currentApplicationStartHandler) Continue(writer http.ResponseWriter, request *http.Request) {
	projectID, ok := positiveProjectID(chi.URLParam(request, "projectID"))
	conversationID := chi.URLParam(request, "conversationID")
	contract := request.URL.Query().Get("execution_contract")
	if !ok || (contract != CurrentContinuationContract &&
		contract != CurrentAuthorizationContinuationContract &&
		contract != CurrentOutputLimitContinuationContract && contract != CurrentStaticContinuationContract) {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
		return
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeRequestFault(writer, request, http.StatusUnsupportedMediaType, faults.ApiInvalidRequest, err)
		return
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}
	actorUserID, ok := user.OwningUserID()
	if !ok {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}

	request.Body = http.MaxBytesReader(writer, request.Body, maxCurrentApplicationStartBody)
	var body currentContinuationBody
	decoder := json.NewDecoder(request.Body)
	if contract == CurrentStaticContinuationContract {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(&body); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			writeRequestFault(writer, request, http.StatusRequestEntityTooLarge, faults.ApiInvalidRequest, err)
			return
		}
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err)
		return
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err)
		return
	}
	if body.ProjectID != projectID || body.ConversationUUID != conversationID || body.MessageID == "" {
		writeUnsupported(writer)
		return
	}
	continuation := agentexecutionapp.CurrentContinuationRequest{
		ProjectID: projectID, ActorUserID: actorUserID,
		ConversationUUID: conversationID, ResponseMessageID: body.MessageID,
		ThreadID:      body.ThreadID,
		TriggerOrigin: startTriggerOrigin(user),
	}
	if contract != CurrentStaticContinuationContract && (body.StaticPauseID != "" || len(body.StaticDecisions) != 0) {
		writeUnsupported(writer)
		return
	}
	switch contract {
	case CurrentStaticContinuationContract:
		if body.HITLResume || body.HITLAction != "" || !absentJSON(body.HITLValue) || !absentJSON(body.HITLDecisions) ||
			!absentJSON(body.MCPTokens) || !absentJSON(body.IgnoredMCPServers) || !absentJSON(body.UserDeclinedMCPServers) ||
			body.AuthorizationRequestID != "" || body.AuthorizationAction != "" {
			writeUnsupported(writer)
			return
		}
		continuation.Kind = agentexecutionapp.CurrentContinuationStatic
		continuation.StaticDecisions = body.StaticDecisions
		continuation.StaticPauseID = body.StaticPauseID
		continuation.StaticInputText = body.UserInput
		if continuation.Validate() != nil {
			writeUnsupported(writer)
			return
		}
	case CurrentOutputLimitContinuationContract:
		if body.ThreadID != "" || body.HITLResume || body.HITLAction != "" ||
			!absentJSON(body.HITLValue) || !absentJSON(body.HITLDecisions) ||
			!absentJSON(body.MCPTokens) || !absentJSON(body.IgnoredMCPServers) ||
			!absentJSON(body.UserDeclinedMCPServers) || body.UserInput != "" ||
			body.AuthorizationRequestID != "" || body.AuthorizationAction != "" {
			writeUnsupported(writer)
			return
		}
		continuation.Kind = agentexecutionapp.CurrentContinuationOutputLimit
	case CurrentContinuationContract:
		decisions, decisionsValid := currentHITLDecisions(body.HITLDecisions)
		if !body.HITLResume || !decisionsValid || !emptyJSONObject(body.MCPTokens) ||
			!emptyJSONArray(body.IgnoredMCPServers) || !emptyJSONArray(body.UserDeclinedMCPServers) ||
			body.AuthorizationRequestID != "" || body.AuthorizationAction != "" {
			writeUnsupported(writer)
			return
		}
		if len(decisions) == 0 {
			value, valid := currentHITLValue(body.HITLAction, body.HITLValue)
			if !currentRootHITLAction(body.HITLAction) || !valid {
				writeUnsupported(writer)
				return
			}
			continuation.Action = body.HITLAction
			continuation.Value = value
		} else {
			if body.HITLAction != "" || !absentJSON(body.HITLValue) {
				writeUnsupported(writer)
				return
			}
			continuation.HITLDecisions = decisions
		}
		continuation.Kind = agentexecutionapp.CurrentContinuationHITL
	case CurrentAuthorizationContinuationContract:
		decisions, decisionsValid := currentAuthorizationDecisions(body.HITLDecisions)
		if body.HITLAction != "" || !absentJSON(body.HITLValue) || !decisionsValid ||
			!currentJSONObject(body.MCPTokens) ||
			!currentJSONArray(body.IgnoredMCPServers) || !currentJSONArray(body.UserDeclinedMCPServers) ||
			(len(decisions) == 0 && (body.HITLResume || body.AuthorizationRequestID == "" ||
				(body.AuthorizationAction != "authorize" && body.AuthorizationAction != "skip"))) ||
			(len(decisions) != 0 && (!body.HITLResume || body.AuthorizationRequestID != "" ||
				body.AuthorizationAction != "")) {
			writeUnsupported(writer)
			return
		}
		continuation.Kind = agentexecutionapp.CurrentContinuationAuthorization
		if len(decisions) == 0 {
			continuation.AuthorizationID = body.AuthorizationRequestID
			continuation.Action = body.AuthorizationAction
		} else {
			continuation.HITLDecisions = decisions
		}
		continuation.MCPTokens = bytes.Clone(body.MCPTokens)
		continuation.IgnoredMCPServers = bytes.Clone(body.IgnoredMCPServers)
		continuation.DeclinedMCPServers = bytes.Clone(body.UserDeclinedMCPServers)
	}
	outcome, err := handler.useCase.ContinueCurrentAgent(
		request.Context(),
		continuation,
	)
	if err != nil {
		handler.writeStartRequestError(writer, request, err,
			slog.String("operation", "Rejected agent execution continuation request"),
			slog.Int64("project_id", projectID.Int64()),
			slog.String("conversation_uuid", conversationID),
			slog.String("continuation_kind", string(continuation.Kind)),
			slog.String("response_message_id", body.MessageID),
		)
		return
	}
	slog.InfoContext(request.Context(), "Accepted agent execution continuation request",
		slog.Int64("project_id", projectID.Int64()),
		slog.String("conversation_uuid", body.ConversationUUID),
		slog.String("continuation_kind", string(continuation.Kind)),
		slog.String("execution_id", outcome.ExecutionID),
		slog.String("command_id", outcome.CommandID),
		slog.String("response_message_id", outcome.ResponseMessageID),
		slog.Bool("created", outcome.Created),
	)
	writeJSON(writer, http.StatusOK, map[string]any{
		"task_id": outcome.ExecutionID, "execution_id": outcome.ExecutionID,
		"command_id": outcome.CommandID, "response_message_id": outcome.ResponseMessageID,
		"events_url": "/api/v2/executions/" + strconv.FormatInt(projectID.Int64(), 10) + "/" + outcome.ExecutionID + "/events",
		"created":    outcome.Created,
	})
}

func writeStartError(writer http.ResponseWriter, err error) {
	writeStartRequestError(writer, nil, err)
}

func writeStartRequestError(writer http.ResponseWriter, request *http.Request, err error, attrs ...slog.Attr) {
	var capacity *executionapp.AdmissionCapacityError
	var governed *agentexecutionapp.GovernedCredentialAdmissionError
	if status, body, refused := safety.HTTPRefusal(err); refused {
		// The kill switch (ADR-0041 decision 1): the code and the scope,
		// never the operator's reason.
		writeJSON(writer, status, body)
		return
	}
	if status, body, refused := agentrelease.HTTPRefusal(err); refused {
		// A release run (ADR-0040 decision 2): the toolkit id and the
		// reason, never a setting.
		writeJSON(writer, status, body)
		return
	}
	if status, body, refused := agentworkforce.HTTPRefusal(err); refused {
		// A retired agent, or one that nests a retired agent (ADR-0050
		// decision 5g): agent_retired or nested_agent_retired.
		writeJSON(writer, status, body)
		return
	}
	if unattendedwire.WriteRefusal(writer, err) {
		return
	}
	switch {
	case errors.As(err, &governed):
		// A governed run resolves toolkit credentials by exact reference and
		// grant only (#1119); the code names the rule, never the credential.
		writeJSON(writer, http.StatusForbidden, map[string]string{
			"error":   "governed_credential_refused",
			"code":    governed.Code,
			"message": "A toolkit of this agent has no governed credential this run may use.",
		})
	case errors.Is(err, agentexecutionapp.ErrInvalidCurrentAgentStart),
		errors.Is(err, agentexecutionapp.ErrInvalidAgentAdmission):
		writeInvalidExecutionRequestFault(writer, request, err, attrs...)
	case pipelinelimits.Refusal(err) != nil:
		writePipelineLimit(writer, pipelinelimits.Refusal(err))
	case applicationcomposition.Refusal(err) != nil:
		writePipelineLimit(writer, applicationcomposition.Refusal(err))
	case approvalpolicy.Refusal(err) != nil:
		// The approval policy's pipeline hitl rule (ADR-0041 decision 5):
		// the message names the node, the tool and the path.
		writePipelineLimit(writer, approvalpolicy.Refusal(err))
	case errors.Is(err, agentexecutionapp.ErrProjectSkillUnknown):
		writeJSON(writer, http.StatusNotFound, map[string]string{
			"error":   "project_skill_unknown",
			"message": "A project skill you picked is not available. Pick it again from the menu.",
		})
	case errors.Is(err, agentexecutionapp.ErrProjectSkillsTooMany):
		// More than five skills named in one message: `~name` mentions and
		// picks together (#3711), without the conversation's pins (#4090).
		// The whole message is refused before dispatch.
		writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
			"error":   "project_skills_limit",
			"message": skillCountMessage(err),
		})
	case errors.Is(err, agentexecutionapp.ErrProjectSkillsTooLarge):
		writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
			"error":   "project_skills_too_large",
			"message": skillTextMessage(err),
		})
	case errors.Is(err, agentexecutionapp.ErrProjectSkillNameConflict):
		writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
			"error":   "project_skill_name_conflict",
			"message": "A project skill you picked has the same name as another skill of this agent.",
		})
	case errors.Is(err, agentexecutionapp.ErrFloorAddressee):
		writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
			"error":   "addressee_not_in_conversation",
			"message": "An agent this message is addressed to is not in the conversation.",
		})
	case errors.Is(err, agentexecutionapp.ErrAgentTargetRequired):
		writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
			"error":   "agent_target_required",
			"message": "This conversation has several agents. Pick the agent this message is for.",
		})
	case errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart):
		// The full chain (stage names, causes) and safe diagnostic codes/ids
		// go to structured logs; the body carries only the registered sentences
		// of typed refusals (never prompts, secrets, or raw SQL).
		logCtx := context.Background()
		if request != nil {
			logCtx = request.Context()
		}
		codes := agentexecutionapp.UnsupportedRefusalCodes(err)
		logAttrs := make([]any, 0, len(attrs)+2)
		for _, attr := range attrs {
			logAttrs = append(logAttrs, attr)
		}
		logAttrs = append(logAttrs, slog.Any("refusal_codes", codes), slog.Any("err", err))
		slog.WarnContext(logCtx, "agent turn refused as unsupported", logAttrs...)
		writeUnsupportedBecause(writer, agentexecutionapp.UnsupportedReasons(err))
	case errors.Is(err, agentexecutionapp.ErrCurrentAgentRegenerationStillFinalizing):
		writer.Header().Set("Retry-After", "1")
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "agent_regeneration_pending",
			"message":   "The previous agent response is still being finalized. Please retry shortly.",
			"retryable": true,
		})
	case errors.Is(err, agentexecutionapp.ErrConversationTurnInFlight):
		// The same retryable code as above: a client that waits for the
		// finalizing answer waits for this one in the same way (#3137).
		writer.Header().Set("Retry-After", "1")
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "agent_regeneration_pending",
			"message":   "Another answer in this conversation is still being written. Please retry when it finishes.",
			"retryable": true,
		})
	case errors.Is(err, agentexecutionapp.ErrConversationLegalHold):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "legal_hold",
			"message":   "This conversation is under legal hold. Its messages cannot be regenerated or edited.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrLocalWorkTurn):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "local_work_turn",
			"message":   "This answer ran on the desktop. Only answers of the cloud executor can be regenerated here.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrCloudTurnNotNewest):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "cloud_turn_not_newest",
			"message":   "Only the newest answer of the cloud executor can be regenerated.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrCloudTurnRunning):
		writer.Header().Set("Retry-After", "5")
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "cloud_turn_running",
			"message":   "The cloud executor is still working in this thread. Wait for its answer, then send again.",
			"retryable": true,
		})
	case errors.Is(err, agentexecutionapp.ErrLocalWorkThread):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "local_work_thread",
			"message":   "This thread works on files on a computer. Continue it in the Elitea desktop app.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrCurrentAgentHITLAlreadyResolved):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "agent_hitl_already_resolved",
			"message":   "This agent approval was already resolved. Refresh the conversation before retrying.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrCurrentAgentAuthorizationAlreadyResolved):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "agent_authorization_already_resolved",
			"message":   "This toolkit authorization request was already resolved. Refresh the conversation before retrying.",
			"retryable": false,
		})
	case errors.Is(err, agentexecutionapp.ErrCurrentAgentOutputLimitAlreadyResolved):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error":     "agent_output_limit_already_resolved",
			"message":   "This output continuation was already started. Refresh the conversation before retrying.",
			"retryable": false,
		})
	case errors.Is(err, executionapp.ErrIdempotencyConflict):
		writeRequestFault(writer, request, http.StatusConflict, faults.ExecutionIdempotencyConflict, err, attrs...)
	case errors.As(err, &capacity):
		writer.Header().Set("Retry-After", "1")
		writeRequestFault(writer, request, http.StatusServiceUnavailable, faults.ExecutionCapacityBusy, err, attrs...)
	default:
		writeRequestFault(writer, request, http.StatusInternalServerError, faults.ExecutionLaunchFailed, err, attrs...)
	}
}

// skillCountMessage says how many skills the message names and how many to
// remove.
func skillCountMessage(err error) string {
	const most = agentexecutionapp.MaxInvokedSkillsPerMessage
	var limit *agentexecutionapp.SkillInvocationLimitError
	switch {
	case !errors.As(err, &limit) || limit.Count <= most:
		return fmt.Sprintf("A message can name at most %d skills, without the skills pinned to the conversation. "+
			"Remove a ~skill mention or a picked skill, then send.", most)
	case limit.Pinned:
		return fmt.Sprintf("This conversation has %d pinned skills. A message applies at most %d of them. Unpin %d, then send.",
			limit.Count, most, limit.Count-most)
	default:
		return fmt.Sprintf("This message names %d skills. A message can name at most %d, without the skills pinned to the conversation. "+
			"Remove %d of the named skills, then send.", limit.Count, most, limit.Count-most)
	}
}

// skillTextMessage says how much skill text the turn has, how much it may have,
// and which skill is the largest.
func skillTextMessage(err error) string {
	const most = agentexecutionapp.MaxSkillTextBytes / 1024
	var limit *agentexecutionapp.SkillTextLimitError
	if !errors.As(err, &limit) {
		return fmt.Sprintf("The skills of this message, pinned and named, hold more than %d KiB of instructions together. "+
			"Remove or unpin a skill, then send.", most)
	}
	remedy := "Remove it or another named skill, or unpin a skill, then send."
	if limit.LargestPinned {
		remedy = "It is pinned to the conversation. Unpin it or another skill, or remove a named skill, then send."
	}
	return fmt.Sprintf("The skills of this message, pinned and named, hold %d KiB of instructions together. A message can use at most %d KiB. "+
		"The largest is \"%s\" (%d KiB). %s", kibCeil(limit.Bytes), most, limit.Largest, kibCeil(limit.LargestBytes), remedy)
}

// kibCeil rounds up, so a text just over the limit never reads as the limit.
func kibCeil(size int) int { return (size + 1023) / 1024 }

// writePipelineLimit answers a shared pipeline admission refusal (size bound,
// node type, unattached toolkit) with its stable code and readable message,
// in the same 422 envelope writeUnsupported uses. The message names at most a
// short printable node id, node type or toolkit name, never other content.
func writePipelineLimit(writer http.ResponseWriter, refusal error) {
	var api *apierr.APIError
	if !errors.As(refusal, &api) {
		writeUnsupported(writer)
		return
	}
	writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{"error": api.Code, "message": api.Message})
}

// ignoredRunInputs names the run inputs of a people-only message that no turn
// reads (ChatMessagePosted.ignored), in a fixed order.
func ignoredRunInputs(llmSettings, mcpTokens json.RawMessage, skills []objectids.SkillID, unattended bool, releaseID int64) []string {
	var ignored []string
	if !absentJSON(llmSettings) {
		ignored = append(ignored, "llm_settings")
	}
	if !absentJSON(mcpTokens) && !emptyJSONObject(mcpTokens) {
		ignored = append(ignored, "mcp_tokens")
	}
	if len(skills) > 0 {
		ignored = append(ignored, "skills")
	}
	if unattended {
		ignored = append(ignored, "unattended")
	}
	if releaseID != 0 {
		ignored = append(ignored, "release_id")
	}
	return ignored
}

func writeUnsupported(writer http.ResponseWriter) {
	writeUnsupportedBecause(writer, nil)
}

// writeUnsupportedBecause is the 422 with the reason the start was refused,
// when one is known. The reasons are the fixed strings the start path wrote
// (agentexecutionapp.UnsupportedReasons), with at most the names of the
// conversation's own toolkits, never a dependency's error text or a request
// value, so they are safe to show to the sender. Without one the
// message stays the generic sentence it always was.
func writeUnsupportedBecause(writer http.ResponseWriter, reasons []string) {
	message := "This agent turn requires the current execution path."
	if len(reasons) > 0 {
		message = "This agent turn cannot start: " + strings.Join(reasons, ": ") + "."
	}
	writeJSON(writer, http.StatusUnprocessableEntity, map[string]string{
		"error":   "unsupported_agent_execution",
		"message": message,
	})
}

// parseMentionedUserIDs merges the two spellings of the mention list into one
// deduplicated, bounded slice.
//
// ABSENT on both is an ordinary message with no mentions, not an error. A
// present value must be a JSON array of positive integers: anything else is a
// client that thinks it tagged somebody and did not, which is worth a 400
// rather than a quietly empty audience.
//
// `maxMentionedUsers` bounds it because the list is attacker-influenced (it is
// whatever the composer put on the wire) and every entry becomes a row: an
// unbounded one turns a single message into an unbounded write.
func parseMentionedUserIDs(snake, camel json.RawMessage) ([]int64, bool) {
	ids := make([]int64, 0, 4)
	seen := make(map[int64]struct{}, 4)
	for _, raw := range []json.RawMessage{snake, camel} {
		if absentJSON(raw) {
			continue
		}
		var parsed []int64
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, false
		}
		for _, id := range parsed {
			if id <= 0 {
				return nil, false
			}
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	if len(ids) > maxMentionedUsers {
		return nil, false
	}
	return ids, true
}

// maxMentionedUsers is the ceiling on one message's named audience. It is
// generous for a human-written message and small enough that no single send
// can write an unbounded number of notification rows.
const maxMentionedUsers = 64

// regenerationUpdatedItem is one entry of `updated_items`, in the shape the
// browser sends (`UserMessage`'s `handleSubmit`: the edited text, the item's
// own uuid when the message carries a stored one, and the item type).
type regenerationUpdatedItem struct {
	UUID     string `json:"uuid"`
	Content  string `json:"content"`
	ItemType string `json:"item_type"`
}

// parseRegenerationEdit reads `updated_items` into the edit a regeneration
// runs from, or reports the body unsupported (issue 980).
//
// It used to be one clause of the handler's gate — `!emptyJSONArray(body.
// UpdatedItems)` — which refused every non-empty value outright: the field was
// carried on the wire, unported, and rejected rather than ignored. So a user
// could open a question, rewrite it, press Save and apply, and collect a 400
// for asking the platform to do the thing the control exists to do.
//
// WHAT IS ADMITTED, and why it is this narrow: exactly one `text_message`
// entry, with non-blank text. The regeneration replaces ONE question with ONE
// rewritten question; a body carrying two text items, an attachment item, or a
// type this server does not write is not an edit of that question but a
// different feature, and admitting it would mean guessing which entry the user
// meant. The length bound is the application layer's
// (`CurrentRegenerationEdit.Validate`), so the two cannot drift.
//
// An ABSENT or empty array is the ordinary retry and yields the zero edit —
// the behaviour every regeneration had before this.
func parseRegenerationEdit(raw json.RawMessage) (agentexecutionapp.CurrentRegenerationEdit, bool) {
	if emptyJSONArray(raw) {
		return agentexecutionapp.CurrentRegenerationEdit{}, true
	}
	var items []regenerationUpdatedItem
	if err := json.Unmarshal(raw, &items); err != nil || len(items) != 1 {
		return agentexecutionapp.CurrentRegenerationEdit{}, false
	}
	item := items[0]
	if item.ItemType != currentTextMessageItemType || strings.TrimSpace(item.Content) == "" {
		return agentexecutionapp.CurrentRegenerationEdit{}, false
	}
	edit := agentexecutionapp.CurrentRegenerationEdit{Text: item.Content, ItemUUID: item.UUID}
	if err := edit.Validate(); err != nil {
		return agentexecutionapp.CurrentRegenerationEdit{}, false
	}
	return edit, true
}

// currentTextMessageItemType is the only `item_type` an edited question may
// name — the same value the admission path writes for a question's text
// (`chat_message_items.item_type`).
const currentTextMessageItemType = "text_message"

func emptyJSONArray(raw json.RawMessage) bool {
	return absentJSON(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("[]"))
}

func emptyJSONObject(raw json.RawMessage) bool {
	return absentJSON(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("{}"))
}

func absentJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func currentJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return json.Valid(trimmed) && len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}'
}

func currentJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return json.Valid(trimmed) && len(trimmed) >= 2 && trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']'
}

func currentRootHITLAction(action string) bool {
	switch action {
	case "approve", "reject", "edit", "block_with_comment", "answer":
		return true
	default:
		return false
	}
}

func currentHITLStringValue(raw json.RawMessage) (string, bool) {
	if absentJSON(raw) {
		return "", true
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func currentHITLValue(action string, raw json.RawMessage) (string, bool) {
	if action != "answer" {
		return currentHITLStringValue(raw)
	}
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) ||
		(trimmed[0] != '{' && trimmed[0] != '"') {
		return "", false
	}
	var decoded any
	if json.Unmarshal(trimmed, &decoded) != nil {
		return "", false
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return "", false
	}
	return string(canonical), true
}

func currentHITLDecisions(raw json.RawMessage) ([]agentexecutionapp.CurrentHITLDecision, bool) {
	if emptyJSONArray(raw) {
		return nil, true
	}
	var objects []map[string]json.RawMessage
	if json.Unmarshal(raw, &objects) != nil || len(objects) == 0 || len(objects) > 16 {
		return nil, false
	}
	decisions := make([]agentexecutionapp.CurrentHITLDecision, 0, len(objects))
	for _, object := range objects {
		for key := range object {
			switch key {
			case "interrupt_id", "tool_call_id", "action", "value":
			default:
				return nil, false
			}
		}
		var decision agentexecutionapp.CurrentHITLDecision
		if json.Unmarshal(object["interrupt_id"], &decision.InterruptID) != nil ||
			json.Unmarshal(object["action"], &decision.Action) != nil {
			return nil, false
		}
		if value, exists := object["tool_call_id"]; exists && json.Unmarshal(value, &decision.ToolCallID) != nil {
			return nil, false
		}
		if value, exists := object["value"]; exists {
			var valid bool
			decision.Value, valid = currentHITLValue(decision.Action, value)
			if !valid {
				return nil, false
			}
		}
		decisions = append(decisions, decision)
	}
	return decisions, true
}

func currentAuthorizationDecisions(raw json.RawMessage) ([]agentexecutionapp.CurrentHITLDecision, bool) {
	if emptyJSONArray(raw) {
		return nil, true
	}
	var objects []map[string]json.RawMessage
	if json.Unmarshal(raw, &objects) != nil || len(objects) == 0 || len(objects) > 16 {
		return nil, false
	}
	decisions := make([]agentexecutionapp.CurrentHITLDecision, 0, len(objects))
	for _, object := range objects {
		for key := range object {
			switch key {
			case "interrupt_id", "tool_call_id", "guardrail_type", "action":
			default:
				return nil, false
			}
		}
		var decision agentexecutionapp.CurrentHITLDecision
		if json.Unmarshal(object["interrupt_id"], &decision.InterruptID) != nil ||
			json.Unmarshal(object["guardrail_type"], &decision.GuardrailType) != nil ||
			json.Unmarshal(object["action"], &decision.Action) != nil {
			return nil, false
		}
		if value, exists := object["tool_call_id"]; exists && json.Unmarshal(value, &decision.ToolCallID) != nil {
			return nil, false
		}
		decisions = append(decisions, decision)
	}
	return decisions, true
}

// positiveCanonicalID parses a path/body id and rejects anything that cannot
// address a real row.
//
// The upper bound is not cosmetic and not merely a CodeQL appeasement. Every id
// parsed here is eventually narrowed to int32 for sqlc (the underlying columns
// are Postgres `integer` — see sqlcgen's ProjectID/ActorUserID/ApplicationID
// int32 fields), and in Go that narrowing is a silent truncation. Without this
// bound, `4294967301` truncates to `5`, so a caller could address a DIFFERENT,
// VALID row by sending an out-of-range id — an aliasing bug, not just a lossy
// conversion. CodeQL flagged the five int32() sites downstream
// (go/incorrect-integer-conversion, alerts 74-78); fixing it here fixes the
// cause rather than each symptom, because this is the only ParseInt in the
// agentexecution request path.
//
// Rejecting is correct rather than clamping: an id above MaxInt32 cannot
// correspond to any row in an `integer` column, so the honest answer to the
// caller is "no such id", which is what the false return produces.
//
// The FormatInt round-trip additionally rejects non-canonical spellings
// ("007", "+5"), so two different strings can never denote the same entity.
func positiveCanonicalID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0 && id <= math.MaxInt32 && strconv.FormatInt(id, 10) == raw
}

func writeRequestFault(writer http.ResponseWriter, request *http.Request, status int, code faults.Code, err error, attrs ...slog.Attr) {
	httperr.Write(writer, request, slog.Default(), status, faults.New(code, err, attrs...))
}

func writeInvalidExecutionRequestFault(writer http.ResponseWriter, request *http.Request, err error, attrs ...slog.Attr) {
	ctx := context.Background()
	if request != nil {
		ctx = request.Context()
	}
	faults.Log(ctx, slog.Default(), slog.LevelWarn, faults.New(faults.ApiInvalidRequest, err, attrs...))
	ref := faults.SupportRef(ctx)
	if ref != "" {
		writer.Header().Set(httperr.SupportRefHeader, ref)
	}
	writeJSON(writer, http.StatusBadRequest, httperr.Body{
		Error:      "Invalid agent execution request",
		Code:       faults.ApiInvalidRequest.String(),
		SupportRef: ref,
	})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

// parseStartAttachments splits every `payload.attachments` filepath into the
// (bucket, name) pair the item rows are keyed by, rejecting the whole request
// if any one of them is malformed. The split itself is the legacy runtime's,
// and lives in the application package so the HTTP layer never decides what a
// column holds.
func parseStartAttachments(
	entries []currentStartAttachment,
) ([]agentexecutionapp.CurrentTurnAttachmentRef, bool) {
	if len(entries) == 0 {
		return nil, true
	}
	refs := make([]agentexecutionapp.CurrentTurnAttachmentRef, 0, len(entries))
	for _, entry := range entries {
		ref, ok := agentexecutionapp.ParseAttachmentFilepath(entry.Filepath)
		if !ok {
			return nil, false
		}
		refs = append(refs, ref)
	}
	return refs, true
}

// startTriggerOrigin is how a start through this route began (shared 0140).
// The browser composer authenticates with a session; an access token is a
// programmatic client (the SDK, a script, a PAT caller). Both are a person
// acting, so the analytics active-user reads count both. The origin only
// tells them apart on the execution row and in /analytics_execution.
func startTriggerOrigin(user auth.User) executiondomain.TriggerOrigin {
	if user.TokenID != "" || strings.EqualFold(user.AuthType, "token") {
		return executiondomain.TriggerOriginAPI
	}
	return executiondomain.TriggerOriginManual
}

// CurrentProjectSkillsPermission is what a caller needs, besides sending a
// message, to put a project skill into a turn: the permission the skills
// screen's "get one skill" route requires.
const CurrentProjectSkillsPermission = "models.applications.skills.details"

// maxProjectSkillPicks is the contract's bound on `payload.skills` (five): a
// body over it answers 400.
const maxProjectSkillPicks = agentexecutionapp.MaxInvokedSkillsPerMessage

// projectSkillPick is one `payload.skills` entry. Unknown keys are refused
// (DisallowUnknownFields below): in particular a skill's own text can never
// ride this field.
type projectSkillPick struct {
	Source string `json:"source"`
	ID     int64  `json:"id"`
}

// parseProjectSkillPicks reads `payload.skills`. Absent or null is no picks.
// A present value must be an array of at most five `{source: "project", id}`
// with positive ids and none repeated; anything else is a client that thinks it
// picked a skill and did not, so the route answers 400 rather than send the
// turn without it. For an array that is only too long, the ids come back with
// false, so the route can say how many there are.
func parseProjectSkillPicks(raw json.RawMessage) ([]objectids.SkillID, bool) {
	if absentJSON(raw) {
		return nil, true
	}
	var picks []projectSkillPick
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&picks); err != nil {
		return nil, false
	}
	ids := make([]objectids.SkillID, 0, len(picks))
	seen := make(map[int64]struct{}, len(picks))
	for _, pick := range picks {
		if pick.Source != "project" || pick.ID <= 0 || pick.ID > math.MaxInt32 {
			return nil, false
		}
		if _, duplicate := seen[pick.ID]; duplicate {
			return nil, false
		}
		seen[pick.ID] = struct{}{}
		ids = append(ids, objectids.SkillIDFromInt64(pick.ID))
	}
	return ids, len(ids) <= maxProjectSkillPicks
}

// callerMayReadProjectSkills answers from the permission set the route's gate
// already resolved for this project and mode, so it asks the resolver nothing
// new and cannot disagree with the gate about who the caller is.
func callerMayReadProjectSkills(request *http.Request, projectID string) bool {
	permissions, ok := apimw.ResolvedProjectPermissions(request.Context(), CurrentApplicationStartMode, projectID)
	if !ok {
		return false
	}
	for _, permission := range permissions {
		if permission == CurrentProjectSkillsPermission {
			return true
		}
	}
	return false
}

// validStartAddressedTo is the addressed_to rule (ADR-0050 decision 7c): at
// most 16 positive, unique participant ids.
func validStartAddressedTo(ids []int64) bool {
	if len(ids) > 16 {
		return false
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// positiveProjectID is positiveCanonicalID for a project id.
func positiveProjectID(raw string) (objectids.ProjectID, bool) {
	id, ok := positiveCanonicalID(raw)
	return objectids.ProjectIDFromInt64(id), ok
}
