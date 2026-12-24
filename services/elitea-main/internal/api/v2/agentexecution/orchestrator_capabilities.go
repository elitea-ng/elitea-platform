package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
)

const (
	CurrentOrchestratorSearchPath      = "/api/v2/elitea_core/orchestrator/capabilities/{projectID}/search"
	CurrentOrchestratorDescribePath    = "/api/v2/elitea_core/orchestrator/capabilities/{projectID}/describe"
	CurrentOrchestratorAdmitLaunchPath = "/api/v2/elitea_core/orchestrator/capabilities/{projectID}/admit_launch"
	maxOrchestratorBodyBytes           = int64(64 * 1024)
)

// OrchestratorCapabilitiesUseCase serves Stage 1 overflow search, Stage 2
// bounded spec retrieval, and Stage 3 delegated launch admission.
type OrchestratorCapabilitiesUseCase interface {
	SearchCapabilities(context.Context, agentexecutionapp.SearchCapabilitiesRequest) (agentexecutionapp.SearchCapabilitiesOutcome, error)
	DescribeCapability(context.Context, agentexecutionapp.DescribeCapabilityRequest) (agentexecutionapp.DescribeCapabilityOutcome, error)
	AdmitDelegatedLaunch(context.Context, agentexecutionapp.AdmitDelegatedLaunchRequest) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error)
}

// OrchestratorCapabilitiesRoute serves the project-scoped Stage 1/2/3 endpoints
// reached both by authenticated actors and by worker InternalToolService via
// platformcall using RunToken AudienceOrchestrator.
type OrchestratorCapabilitiesRoute struct {
	handler http.Handler
}

var ErrInvalidOrchestratorCapabilitiesRoute = errors.New("invalid orchestrator capabilities route dependencies")

// NewOrchestratorCapabilitiesRoute wires auth + RunToken(AudienceOrchestrator)
// + project RBAC around the public Stage 1/2 capability discovery handlers.
// Stage 3 launch admission (/admit_launch) is wired separately on the internal
// platform listener only (never exposed on the public HTTP router).
func NewOrchestratorCapabilitiesRoute(
	useCase OrchestratorCapabilitiesUseCase,
	authConfig apimw.AuthConfig,
	runTokens apimw.RunTokenValidator,
	permissions auth.PermissionResolver,
) (*OrchestratorCapabilitiesRoute, error) {
	return newOrchestratorCapabilitiesRoute(useCase, authConfig, runTokens, permissions, false)
}

// NewOrchestratorAdmitLaunchRoute constructs the internal-only Stage 3 route
// served exclusively by internaltoolgrpc over the mTLS platform listener.
func NewOrchestratorAdmitLaunchRoute(
	useCase OrchestratorCapabilitiesUseCase,
	authConfig apimw.AuthConfig,
	runTokens apimw.RunTokenValidator,
	permissions auth.PermissionResolver,
) (*OrchestratorCapabilitiesRoute, error) {
	return newOrchestratorCapabilitiesRoute(useCase, authConfig, runTokens, permissions, true)
}

func newOrchestratorCapabilitiesRoute(
	useCase OrchestratorCapabilitiesUseCase,
	authConfig apimw.AuthConfig,
	runTokens apimw.RunTokenValidator,
	permissions auth.PermissionResolver,
	internalAdmitOnly bool,
) (*OrchestratorCapabilitiesRoute, error) {
	if useCase == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, ErrInvalidOrchestratorCapabilitiesRoute
	}
	scopedAuth := authConfig
	if runTokens != nil {
		scopedAuth.RunTokens = &apimw.RunTokenScope{
			Audience:  runtoken.AudienceOrchestrator,
			Validator: runTokens,
			Project:   func(r *http.Request) string { return chi.URLParam(r, "projectID") },
		}
	}
	h := &orchestratorCapabilitiesHandler{useCase: useCase}
	wrap := func(fn http.HandlerFunc) http.Handler {
		ep := http.Handler(fn)
		ep = apimw.RequireResolvedPermissionsForProject(
			permissions,
			CurrentApplicationStartMode,
			func(request *http.Request) (string, bool) {
				projectID := chi.URLParam(request, "projectID")
				_, valid := positiveCanonicalID(projectID)
				return projectID, valid
			},
			CurrentApplicationStartPermission,
		)(ep)
		return apimw.Auth(scopedAuth)(ep)
	}
	router := chi.NewRouter()
	if internalAdmitOnly {
		router.Method(http.MethodPost, CurrentOrchestratorAdmitLaunchPath, wrap(h.AdmitLaunch))
	} else {
		router.Method(http.MethodPost, CurrentOrchestratorSearchPath, wrap(h.Search))
		router.Method(http.MethodPost, CurrentOrchestratorDescribePath, wrap(h.Describe))
	}
	return &OrchestratorCapabilitiesRoute{handler: router}, nil
}

func (route *OrchestratorCapabilitiesRoute) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if route == nil || route.handler == nil {
		http.NotFound(writer, request)
		return
	}
	route.handler.ServeHTTP(writer, request)
}

type orchestratorCapabilitiesHandler struct {
	useCase OrchestratorCapabilitiesUseCase
}

type searchCapabilitiesBody struct {
	Query string   `json:"query"`
	Kinds []string `json:"kinds"`
	Tags  []string `json:"tags"`
	Limit int      `json:"limit"`
}

type describeCapabilityBody struct {
	Kind      string                         `json:"kind"`
	ID        int64                          `json:"id"`
	VersionID objectids.ApplicationVersionID `json:"version_id"`
}

type admitDelegatedLaunchBody struct {
	ParentExecutionID string                         `json:"parent_execution_id"`
	ParentGeneration  uint64                         `json:"parent_generation"`
	Kind              string                         `json:"kind"`
	ID                int64                          `json:"id"`
	VersionID         objectids.ApplicationVersionID `json:"version_id"`
	ActiveAncestorIDs []int64                        `json:"active_ancestor_ids"`
	CurrentDepth      uint32                         `json:"current_depth"`
}

func decodeOrchestratorJSON(writer http.ResponseWriter, request *http.Request, dst any) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeRequestFault(writer, request, http.StatusUnsupportedMediaType, faults.ApiInvalidRequest, err)
		return false
	}
	request.Body = http.MaxBytesReader(writer, request.Body, maxOrchestratorBodyBytes)
	dec := json.NewDecoder(request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, err)
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeRequestFault(writer, request, http.StatusBadRequest, faults.ApiInvalidRequest, errors.New("trailing request body"))
		return false
	}
	return true
}

func rawJSONOrNil(raw []byte) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.RawMessage(raw)
}

func orchestratorActor(writer http.ResponseWriter, request *http.Request) (int64, int64, bool) {
	projectID, ok := positiveProjectID(chi.URLParam(request, "projectID"))
	if !ok {
		writeInvalidExecutionRequestFault(writer, request, nil)
		return 0, 0, false
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		writeJSON(writer, http.StatusUnauthorized, map[string]string{
			"error":   "unauthorized",
			"message": "authentication is required",
		})
		return 0, 0, false
	}
	actorUserID, ok := user.OwningUserID()
	if !ok || actorUserID <= 0 {
		writeJSON(writer, http.StatusUnauthorized, map[string]string{
			"error":   "unauthorized",
			"message": "authentication is required",
		})
		return 0, 0, false
	}
	return projectID.Int64(), actorUserID, true
}

func writeCapabilityError(writer http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, agentexecutionapp.ErrCapabilityNotFound):
		writeJSON(writer, http.StatusNotFound, map[string]string{
			"error":   "not_found",
			"message": "capability not found",
		})
	case errors.Is(err, agentexecutionapp.ErrInvalidCurrentAgentStart):
		writeInvalidExecutionRequestFault(writer, request, err)
	default:
		httperr.Write(writer, request, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
	}
}

func (h *orchestratorCapabilitiesHandler) Search(writer http.ResponseWriter, request *http.Request) {
	projectID, actorUserID, ok := orchestratorActor(writer, request)
	if !ok {
		return
	}
	var body searchCapabilitiesBody
	if !decodeOrchestratorJSON(writer, request, &body) {
		return
	}
	out, err := h.useCase.SearchCapabilities(request.Context(), agentexecutionapp.SearchCapabilitiesRequest{
		ProjectID:   objectids.ProjectIDFromInt64(projectID),
		ActorUserID: actorUserID,
		Query:       strings.TrimSpace(body.Query),
		Kinds:       body.Kinds,
		Tags:        body.Tags,
		Limit:       body.Limit,
	})
	if err != nil {
		writeCapabilityError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"items":          out.Items,
		"total_matching": out.TotalMatching,
	})
}

func (h *orchestratorCapabilitiesHandler) Describe(writer http.ResponseWriter, request *http.Request) {
	projectID, actorUserID, ok := orchestratorActor(writer, request)
	if !ok {
		return
	}
	var body describeCapabilityBody
	if !decodeOrchestratorJSON(writer, request, &body) {
		return
	}
	out, err := h.useCase.DescribeCapability(request.Context(), agentexecutionapp.DescribeCapabilityRequest{
		ProjectID:   objectids.ProjectIDFromInt64(projectID),
		ActorUserID: actorUserID,
		Kind:        strings.TrimSpace(body.Kind),
		ID:          body.ID,
		VersionID:   body.VersionID,
	})
	if err != nil {
		writeCapabilityError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"id":         out.ID,
		"version_id": out.VersionID,
		"kind":       out.Kind,
		"name":       out.Name,
		"trust":      out.Trust,
		"spec_json":  rawJSONOrNil(out.SpecJSON),
		"truncated":  out.Truncated,
	})
}

func (h *orchestratorCapabilitiesHandler) AdmitLaunch(writer http.ResponseWriter, request *http.Request) {
	projectID, actorUserID, ok := orchestratorActor(writer, request)
	if !ok {
		return
	}
	var body admitDelegatedLaunchBody
	if !decodeOrchestratorJSON(writer, request, &body) {
		return
	}
	out, err := h.useCase.AdmitDelegatedLaunch(request.Context(), agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         objectids.ProjectIDFromInt64(projectID),
		ActorUserID:       actorUserID,
		ParentExecutionID: strings.TrimSpace(body.ParentExecutionID),
		ParentGeneration:  body.ParentGeneration,
		Kind:              strings.TrimSpace(body.Kind),
		ID:                body.ID,
		VersionID:         body.VersionID,
		ActiveAncestorIDs: ancestorIDs(body.ActiveAncestorIDs),
		CurrentDepth:      body.CurrentDepth,
	})
	if err != nil {
		writeCapabilityError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"admitted":                out.Admitted,
		"refusal_code":            out.RefusalCode,
		"refusal_message":         out.RefusalMessage,
		"application_id":          out.ApplicationID,
		"version_id":              out.VersionID,
		"kind":                    out.Kind,
		"name":                    out.Name,
		"frozen_application_json": rawJSONOrNil(out.FrozenApplicationJSON),
		"grant_json":              rawJSONOrNil(out.GrantJSON),
		"required_toolkit_types":  out.RequiredToolkitTypes,
		"required_data_classes":   out.RequiredDataClasses,
	})
}

// ancestorIDs reads the numbers of the request into the id type of the agents.
func ancestorIDs(ids []int64) []objectids.ApplicationID {
	if ids == nil {
		return nil
	}
	out := make([]objectids.ApplicationID, len(ids))
	for i, id := range ids {
		out[i] = objectids.ApplicationIDFromInt64(id)
	}
	return out
}
