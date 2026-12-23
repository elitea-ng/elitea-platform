package agentexecution

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/go-chi/chi/v5"
)

const (
	CurrentAgentCancelPath       = "/api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}"
	CurrentAgentCancelMode       = auth.PermissionModeDefault
	CurrentAgentCancelPermission = "models.chat.task.delete"
)

var ErrInvalidCurrentAgentCancelRoute = errors.New("invalid current agent-cancel route dependencies")

type CurrentAgentCanceller interface {
	Cancel(
		context.Context,
		agentexecutionapp.CurrentAgentCancelRequest,
	) (agentexecutionapp.CurrentAgentCancelOutcome, error)
}

var _ CurrentAgentCanceller = (*agentexecutionapp.CurrentAgentCancellationService)(nil)

// CurrentAgentCancelRoute preserves the current DELETE contract while binding
// the stop to the exact Go-owned response and durable execution server-side.
type CurrentAgentCancelRoute struct {
	handler http.Handler
}

func NewCurrentAgentCancelRoute(
	canceller CurrentAgentCanceller,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
) (*CurrentAgentCancelRoute, error) {
	if canceller == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, ErrInvalidCurrentAgentCancelRoute
	}
	handler := &currentAgentCancelHandler{canceller: canceller}
	endpoint := http.Handler(http.HandlerFunc(handler.cancel))
	endpoint = apimw.RequireResolvedPermissionsForProject(
		permissions,
		CurrentAgentCancelMode,
		func(request *http.Request) (string, bool) {
			projectID := chi.URLParam(request, "projectID")
			_, valid := positiveCanonicalID(projectID)
			return projectID, valid
		},
		CurrentAgentCancelPermission,
	)(endpoint)
	endpoint = apimw.Auth(authConfig)(endpoint)

	router := chi.NewRouter()
	router.Method(http.MethodDelete, CurrentAgentCancelPath, endpoint)
	return &CurrentAgentCancelRoute{handler: router}, nil
}

func (route *CurrentAgentCancelRoute) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if route == nil || route.handler == nil {
		http.NotFound(writer, request)
		return
	}
	route.handler.ServeHTTP(writer, request)
}

type currentAgentCancelHandler struct {
	canceller CurrentAgentCanceller
}

func (handler *currentAgentCancelHandler) cancel(writer http.ResponseWriter, request *http.Request) {
	projectID, validProject := positiveProjectID(chi.URLParam(request, "projectID"))
	user, authenticated := auth.UserFromContext(request.Context())
	if !authenticated {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}
	actorUserID, owningUser := user.OwningUserID()
	if !owningUser {
		writeRequestFault(writer, request, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return
	}
	responseMessageID := agentexecutionapp.CanonicalCurrentAgentResponseMessageID(
		chi.URLParam(request, "responseMessageID"),
	)
	requestModel := agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID:         projectID.Int64(),
		ActorUserID:       actorUserID,
		ResponseMessageID: responseMessageID,
	}
	if !validProject || requestModel.Validate() != nil {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
		return
	}
	outcome, err := handler.canceller.Cancel(request.Context(), requestModel)
	if err != nil {
		writeCurrentAgentCancelError(writer, request, err, responseMessageID)
		return
	}
	slog.InfoContext(request.Context(), "Accepted agent execution cancel request",
		slog.Int64("project_id", projectID.Int64()),
		slog.String("response_message_id", responseMessageID),
		slog.Bool("deleted", outcome.Deleted),
		slog.Bool("salvaged", outcome.Salvaged),
		slog.Bool("replay", outcome.Replay),
	)
	writer.WriteHeader(http.StatusNoContent)
}

func writeCurrentAgentCancelError(writer http.ResponseWriter, request *http.Request, err error, responseMessageID string) {
	switch {
	case errors.Is(err, agentexecutionapp.ErrInvalidCurrentAgentCancel):
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err,
			slog.String("response_message_id", responseMessageID))
	case errors.Is(err, agentexecutionapp.ErrCurrentAgentCancelNotAllowed):
		// The repository deliberately does not disclose whether a response is
		// absent, already terminal, stale, or owned by another actor. Do not turn
		// that safe ambiguity into a false claim that another user owns the run.
		writeRequestFault(writer, request, http.StatusConflict, faults.ExecutionCancelNotAllowed, err,
			slog.String("response_message_id", responseMessageID))
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeRequestFault(writer, request, http.StatusGatewayTimeout, faults.ApiGatewayTimeout, err,
			slog.String("response_message_id", responseMessageID))
	default:
		writeRequestFault(writer, request, http.StatusBadGateway, faults.ExecutionCancelFailed, err,
			slog.String("response_message_id", responseMessageID))
	}
}
