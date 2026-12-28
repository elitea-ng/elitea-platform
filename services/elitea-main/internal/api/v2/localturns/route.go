// Package localturns serves the desktop local turn operations (ADR-0029
// decision 5c, client contract 1.5): startLocalTurn and commitLocalTurn. See
// internal/application/localturn for the rules.
package localturns

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const (
	StartPath  = "/api/v2/elitea_core/local_turn/prompt_lib/{projectID}/{conversationID}"
	CommitPath = "/api/v2/elitea_core/local_turn_commit/prompt_lib/{projectID}/{executionID}"
	// Permission is the chat send's: a local turn writes the same messages.
	// 0068 already grants it, so no migration seeds anything.
	Permission = "models.chat.messages.create"
	Mode       = auth.PermissionModeDefault

	maxStartBody  = int64(512 * 1024)
	maxCommitBody = int64(8 * 1024 * 1024)
)

var ErrInvalidRoute = errors.New("invalid local turn route dependencies")

// UseCase is *localturn.Service.
type UseCase interface {
	Start(context.Context, localturn.StartRequest) (localturn.StartOutcome, error)
	Commit(context.Context, localturn.CommitRequest) (localturn.CommittedTurn, error)
}

var _ UseCase = (*localturn.Service)(nil)

// Route is both operations behind their own Auth and project permission, the
// way the chat execution routes are composed.
type Route struct {
	handler http.Handler
	h       *handler
}

func NewRoute(useCase UseCase, authConfig apimw.AuthConfig, permissions auth.PermissionResolver) (*Route, error) {
	// No Form-plane requirement: only a token caller is ever served (see
	// caller), and an OIDC-only deployment's group has no Form plane.
	if useCase == nil || authConfig.PrincipalValidator == nil || permissions == nil {
		return nil, ErrInvalidRoute
	}
	h := &handler{useCase: useCase}
	gate := func(endpoint http.HandlerFunc) http.Handler {
		wrapped := apimw.RequireResolvedPermissionsForProject(
			permissions, Mode,
			func(request *http.Request) (string, bool) {
				projectID := chi.URLParam(request, "projectID")
				_, valid := objectids.Param[objectids.ProjectID](projectID)
				return projectID, valid
			},
			Permission,
		)(endpoint)
		return apimw.Auth(authConfig)(wrapped)
	}
	router := chi.NewRouter()
	router.Method(http.MethodPost, StartPath, gate(h.start))
	router.Method(http.MethodPost, CommitPath, gate(h.commit))
	router.Method(http.MethodPost, ScreenshotPath, gate(h.uploadScreenshot))
	router.Method(http.MethodPost, RunBriefPath, gate(h.runBrief))
	router.Method(http.MethodPost, RunCheckPath, gate(h.runCheck))
	router.Method(http.MethodPost, HandFloorPath, gate(h.handFloor))
	router.Method(http.MethodPost, HandSkipPath, gate(h.skipHands))
	return &Route{handler: router, h: h}, nil
}

// WithRunBriefs serves runBrief and runCheck (ADR-0045 decision 11).
// Without it, both answer 503 run_brief_unavailable.
func (route *Route) WithRunBriefs(goals RunBriefs) *Route {
	if route != nil && route.h != nil && goals != nil {
		route.h.goals = goals
	}
	return route
}

func (route *Route) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if route == nil || route.handler == nil {
		http.NotFound(writer, request)
		return
	}
	route.handler.ServeHTTP(writer, request)
}

type handler struct {
	useCase  UseCase
	goals    RunBriefs
	computer ComputerUse
	hands    Hands
}

type startBody struct {
	QuestionID    string                  `json:"question_id"`
	UserInput     string                  `json:"user_input"`
	ParticipantID objectids.ParticipantID `json:"participant_id"`
	// Unattended is the turn's grant (ADR-0045, client contract 1.30).
	Unattended *unattendedBody `json:"unattended"`
	// AddressedTo are the agents the person addressed, and FloorTurn a
	// later turn of a routed message (ADR-0050 decision 7f, contract 1.47).
	AddressedTo []objectids.ParticipantID `json:"addressed_to"`
	FloorTurn   *floorTurnBody            `json:"floor_turn"`
}

type floorTurnBody struct {
	QuestionID string `json:"question_id"`
	Position   int    `json:"position"`
	// HandID names a queued hand-off (ADR-0061 decision 3c, contract 1.68).
	HandID string `json:"hand_id"`
}

func (body *floorTurnBody) ref() *localturn.FloorTurnRef {
	if body == nil {
		return nil
	}
	return &localturn.FloorTurnRef{QuestionID: body.QuestionID, Position: body.Position, HandID: body.HandID}
}

// floorStarted is LocalTurnStarted.floor.
func floorStarted(floor localturn.FloorStarted) map[string]any {
	return map[string]any{
		"question_id": floor.QuestionID,
		"position":    floor.Position,
		"targets":     floor.Targets,
		"agents":      floorAgents(floor.Agents),
	}
}

// floorAgents is LocalTurnFloorAgent[]: application_id only for an agent
// of the turn's project (contract 1.68).
func floorAgents(list []localturn.FloorAgent) []map[string]any {
	agents := make([]map[string]any, 0, len(list))
	for _, agent := range list {
		entry := map[string]any{
			"participant_id": agent.ParticipantID, "name": agent.Name, "executor": agent.Executor,
		}
		if agent.ApplicationID.Valid() {
			entry["application_id"] = agent.ApplicationID
		}
		agents = append(agents, entry)
	}
	return agents
}

// handOffStarted is LocalTurnStarted.hand_off (ADR-0061 decision 3c).
func handOffStarted(hand localturn.HandOffStarted) map[string]any {
	return map[string]any{
		"hand_id":             hand.HandID,
		"from_participant_id": hand.FromParticipantID,
		"from_name":           hand.FromName,
		"message":             hand.Message,
		"user_input":          hand.UserInput,
		"agents":              floorAgents(hand.Agents),
	}
}

type commitBody struct {
	UserMessage struct {
		Content string `json:"content"`
	} `json:"user_message"`
	// SteeringMessages are the texts the turn took while it ran (contract 1.27).
	SteeringMessages []struct {
		Content string `json:"content"`
	} `json:"steering_messages"`
	AssistantMessage struct {
		Content string `json:"content"`
		IsError bool   `json:"is_error"`
		Error   string `json:"error"`
		// ModelName is the model the turn ran on (#1228).
		ModelName string `json:"model_name"`
	} `json:"assistant_message"`
	ToolCalls     json.RawMessage            `json:"tool_calls"`
	ThinkingSteps []json.RawMessage          `json:"thinking_steps"`
	HITLExchanges []localturn.HITLExchange   `json:"hitl_exchanges"`
	LocalWork     *localturn.LocalWorkReport `json:"local_work"`
	// ContextSummary is the turn's latest v1 context summary (#1368).
	ContextSummary json.RawMessage `json:"context_summary"`
	// ChainOutcome ends the turn's unattended chain (ADR-0045); only on
	// the commit of the chain's last turn.
	ChainOutcome string `json:"chain_outcome"`
	// Consults are the thread members the turn consulted locally (ADR-0061
	// decision 3e, contract 1.68).
	Consults []localturn.Consult `json:"consults"`
	// SignalContract says the step records carry `outcome_kind` (ADR-0058
	// E9.8a, contract 1.79); absent is a desktop from before.
	SignalContract *int64 `json:"signal_contract"`
}

// caller is the token principal both operations require. A local turn is a
// desktop (native token) or programmatic (PAT) operation; a browser session
// has no local machine to run it on.
func caller(writer http.ResponseWriter, request *http.Request) (auth.User, objectids.UserID, bool) {
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return auth.User{}, objectids.UserID{}, false
	}
	actor, ok := user.OwningUserID()
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return auth.User{}, objectids.UserID{}, false
	}
	if user.TokenID == "" || !strings.EqualFold(user.AuthType, "token") {
		desktopwire.WriteError(writer, http.StatusForbidden, "local_turn_requires_token",
			"Local turns need a native app token or a personal access token.")
		return auth.User{}, objectids.UserID{}, false
	}
	return user, actor, true
}

func decodeBody(writer http.ResponseWriter, request *http.Request, limit int64, into any) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		desktopwire.WriteError(writer, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return false
	}
	request.Body = http.MaxBytesReader(writer, request.Body, limit)
	decoder := json.NewDecoder(request.Body)
	if err := decoder.Decode(into); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			desktopwire.WriteError(writer, http.StatusRequestEntityTooLarge, "request_too_large", "request body too large")
			return false
		}
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_local_turn", "Invalid local turn request")
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_local_turn", "Invalid local turn request")
		return false
	}
	return true
}

func (h *handler) start(writer http.ResponseWriter, request *http.Request) {
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(request, "projectID"))
	if !ok {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_local_turn", "Invalid local turn request")
		return
	}
	user, actor, ok := caller(writer, request)
	if !ok {
		return
	}
	var body startBody
	if !decodeBody(writer, request, maxStartBody, &body) {
		return
	}
	outcome, err := h.useCase.Start(request.Context(), localturn.StartRequest{
		ProjectID: projectID, ActorUserID: actor, TokenID: user.TokenID,
		NativeClientID: user.NativeClientID, ConversationUUID: chi.URLParam(request, "conversationID"),
		QuestionID: body.QuestionID, UserInput: body.UserInput, ParticipantID: body.ParticipantID,
		AuditRoute: StartPath, Unattended: body.Unattended.request(),
		AddressedTo: body.AddressedTo, FloorTurn: body.FloorTurn.ref(),
	})
	if err != nil {
		writeUseCaseError(request.Context(), writer, "start", err)
		return
	}
	started := map[string]any{
		"execution_id":        outcome.ExecutionID,
		"question_id":         outcome.QuestionID,
		"response_message_id": outcome.ResponseMessageID,
		"conversation_uuid":   outcome.ConversationUUID,
		"participant_id":      outcome.ParticipantID,
		"expires_at":          outcome.ExpiresAt.UTC().Format(time.RFC3339Nano),
		"created":             outcome.Created,
		"memory_recall": map[string]any{
			"text":       outcome.Recall.Text,
			"count":      outcome.Recall.Count,
			"memory_ids": outcome.Recall.IDs,
		},
	}
	if outcome.Unattended != nil {
		started["unattended"] = unattendedStarted(*outcome.Unattended)
	}
	if outcome.Floor != nil {
		started["floor"] = floorStarted(*outcome.Floor)
	}
	if outcome.HandOff != nil {
		started["hand_off"] = handOffStarted(*outcome.HandOff)
	}
	started["executor"] = outcome.Executor
	// The project's computer use setting (ADR-0047 decision 9, contract 1.41).
	started["computer_use"] = h.computerUseStarted(request.Context(), projectID)
	desktopwire.WriteJSON(writer, http.StatusOK, started)
}

func (h *handler) commit(writer http.ResponseWriter, request *http.Request) {
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(request, "projectID"))
	if !ok {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_local_turn", "Invalid local turn request")
		return
	}
	user, actor, ok := caller(writer, request)
	if !ok {
		return
	}
	var body commitBody
	if !decodeBody(writer, request, maxCommitBody, &body) {
		return
	}
	report := localturn.LocalWorkReport{}
	if body.LocalWork != nil {
		report = *body.LocalWork
	}
	var steering []string
	for _, message := range body.SteeringMessages {
		steering = append(steering, message.Content)
	}
	turn, err := h.useCase.Commit(request.Context(), localturn.CommitRequest{
		ProjectID: projectID, ActorUserID: actor, ExecutionID: chi.URLParam(request, "executionID"),
		Credential:       localturn.Credential{TokenID: user.TokenID, NativeClientID: user.NativeClientID},
		UserMessage:      body.UserMessage.Content,
		SteeringMessages: steering,
		AssistantMessage: body.AssistantMessage.Content,
		AssistantIsError: body.AssistantMessage.IsError,
		AssistantError:   body.AssistantMessage.Error,
		ModelName:        body.AssistantMessage.ModelName,
		ContextSummary:   body.ContextSummary,
		ToolCalls:        body.ToolCalls, ThinkingSteps: body.ThinkingSteps,
		HITLExchanges: body.HITLExchanges, Report: report, AuditRoute: CommitPath,
		ChainOutcome: body.ChainOutcome, Consults: body.Consults,
		SignalContract: body.SignalContract,
	})
	if err != nil {
		writeUseCaseError(request.Context(), writer, "commit", err)
		return
	}
	desktopwire.WriteJSON(writer, http.StatusOK, map[string]any{
		"execution_id":        turn.ExecutionID,
		"conversation_uuid":   turn.ConversationUUID,
		"question_message_id": turn.QuestionMessageID,
		"response_message_id": turn.ResponseMessageID,
		"memories_used":       turn.MemoriesUsed,
		"committed_at":        turn.CommittedAt.UTC().Format(time.RFC3339Nano),
		"created":             turn.Created,
	})
}

func writeUseCaseError(ctx context.Context, writer http.ResponseWriter, operation string, err error) {
	if writeUnattendedError(writer, err) {
		return
	}
	switch {
	case errors.Is(err, localturn.ErrInvalid):
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_local_turn", "Invalid local turn request")
	case errors.Is(err, localturn.ErrLocalWorkDisabled):
		desktopwire.WriteError(writer, http.StatusForbidden, "local_work_disabled",
			"Local work is turned off for this deployment (native client policy local_work.allowed).")
	case errors.Is(err, localturn.ErrNotFound):
		desktopwire.WriteError(writer, http.StatusNotFound, "local_turn_not_found",
			"The conversation or the local turn was not found for this caller.")
	case errors.Is(err, localturn.ErrParticipant):
		desktopwire.WriteError(writer, http.StatusUnprocessableEntity, "local_turn_participant",
			"The answering participant is not an agent or model participant of this conversation.")
	case errors.Is(err, localturn.ErrAgentTargetRequired):
		desktopwire.WriteError(writer, http.StatusUnprocessableEntity, "agent_target_required",
			"This thread holds several agents: address one, or set a lead.")
	case errors.Is(err, localturn.ErrAddressee):
		desktopwire.WriteError(writer, http.StatusUnprocessableEntity, "addressee_not_in_conversation",
			"An addressed agent is not an agent of this thread.")
	case errors.Is(err, localturn.ErrFloorTurn):
		desktopwire.WriteError(writer, http.StatusConflict, "floor_turn_refused",
			"This turn is not the next agent of a message Main routed in this thread.")
	case errors.Is(err, localturn.ErrFloorSuperseded):
		desktopwire.WriteError(writer, http.StatusConflict, "floor_turn_superseded",
			"A newer message started in this thread, so the earlier message's remaining agents do not answer.")
	case errors.Is(err, localturn.ErrNotLive):
		desktopwire.WriteError(writer, http.StatusConflict, "local_turn_not_live",
			"This local turn is committed or past its deadline, so it cannot hand the floor.")
	case errors.Is(err, localturn.ErrConflict):
		desktopwire.WriteError(writer, http.StatusConflict, "local_turn_conflict",
			"The question id is already used by another turn.")
	case errors.Is(err, localturn.ErrAlreadyCommitted):
		desktopwire.WriteError(writer, http.StatusConflict, "local_turn_already_committed",
			"This local turn is already committed.")
	case errors.Is(err, localturn.ErrThreadExecutorIsCloud):
		desktopwire.WriteError(writer, http.StatusConflict, "thread_executor_is_cloud",
			"This thread is with the cloud executor. Take it back before you run a local turn.")
	case errors.Is(err, localturn.ErrExpired):
		desktopwire.WriteError(writer, http.StatusGone, "local_turn_expired",
			"This local turn passed its deadline. Start a new turn with a new question id.")
	case errors.Is(err, localturn.ErrUnavailable):
		writer.Header().Set("Retry-After", "1")
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "local_turn_unavailable",
			"The local turn cannot be served right now. Retry with the same body.")
	default:
		slog.ErrorContext(ctx, "local turn failed", "operation", operation, "err", err)
		desktopwire.WriteError(writer, http.StatusInternalServerError, "local_turn_failed", "The local turn could not be recorded.")
	}
}
