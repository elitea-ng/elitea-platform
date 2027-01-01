// Package internaltoolgrpc serves elitea.runtime.v1.InternalToolService on
// elitea-main's platform gRPC listener (#1359 U5):
//
//   - ListTools and CallTool are the agent worker's internal MCP builders,
//     which its MCP client used to reach as streamable HTTP at
//     /app/{project}/mcp/{scope} on the platform listener;
//   - InvokeToolkit is the Inventory engine's `investigate` source call, which
//     was POST /api/v2/elitea_core/test_tool/prompt_lib/{project}/{toolkit}.
//
// Each RPC is that request, run in process through the public handler
// (internal/transport/platformcall): the same authentication, project-access
// check, MCP gate and handler an external MCP client or the toolkit route's
// HTTP caller reaches. An HTTP refusal is a gRPC status mapped from the HTTP
// status with the status and body in the `elitea-internal-tool-refusal-bin`
// trailer (runtimev1.InternalToolRefusalV1); a JSON-RPC error is in band.
// Who may call is decided first, by the platform listener's grpcauth.Policy.
package internaltoolgrpc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/platformcall"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// RefusalTrailer is the trailer that carries a runtimev1.InternalToolRefusalV1.
const RefusalTrailer = "elitea-internal-tool-refusal-bin"

// Progress stages.
const (
	StageAdmitted = "admitted"
	StageRunning  = "running"
)

const (
	// maxAnswerBytes caps one JSON answer or SSE event. A tool result
	// travels in one message on the listener, under its 16 MiB cap.
	maxAnswerBytes = runtimegrpc.PlatformMaxMessageBytes - 64<<10
	// maxRefusalBytes caps a refusal body kept for the trailer.
	maxRefusalBytes = 64 << 10
	// maxRequestBytes is the MCP endpoint's own request cap.
	maxRequestBytes = 1 << 20
	maxNameBytes    = 256
)

// keepaliveInterval is how often a waiting call reports it is still
// running. A variable so tests can shorten it.
var keepaliveInterval = 15 * time.Second

// OBOValidator enforces signed internal OBO run tokens (eio1.) on InternalToolService
// alongside mTLS grpcauth.
type OBOValidator interface {
	ValidateOBOGRPC(ctx context.Context, token string, targetProjectID objectids.ProjectID, requiredOp string) error
}

// Server implements runtimev1.InternalToolServiceServer over the public
// HTTP handler (and optional internal-only handlers for Stage 3 admit_launch
// and frozen-manifest ReadSkillFile).
type Server struct {
	runtimev1.UnimplementedInternalToolServiceServer
	handler          http.Handler
	admitHandler     http.Handler
	skillFileHandler http.Handler
	oboValidator     OBOValidator
	providers        []ProviderFacade
	// governedProviders serves the provider bridge's in-process calls for a
	// governed run's token (#4015, ADR-0039 A1.6); nil refuses them.
	governedProviders http.Handler
	// adminTools and runActors serve the admin assistant's tool calls
	// (ListAdminTools, CallAdminTool); nil refuses them.
	adminTools AdminToolExecutor
	runActors  RunActorValidator
	logger     *slog.Logger
}

// NewServer builds the service over handler, elitea-main's public handler.
func NewServer(handler http.Handler, logger *slog.Logger) (*Server, error) {
	if handler == nil {
		return nil, errors.New("internaltoolgrpc: the public handler is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{handler: handler, logger: logger}, nil
}

// WithAdmitLaunchHandler attaches the internal-only Stage 3 admit_launch
// handler served strictly over mTLS gRPC (never mounted on the public router).
func (s *Server) WithAdmitLaunchHandler(handler http.Handler) *Server {
	s.admitHandler = handler
	return s
}

// WithInternalOBO attaches an eio1. internal OBO verifier to InternalToolService.
func (s *Server) WithInternalOBO(validator OBOValidator) *Server {
	s.oboValidator = validator
	return s
}

// WithSkillFileHandler attaches the internal-only frozen ReadSkillFile handler
// served strictly over mTLS gRPC (never mounted on the public router).
func (s *Server) WithSkillFileHandler(handler http.Handler) *Server {
	s.skillFileHandler = handler
	return s
}

// PlatformService declares the service for the platform listener, admitting
// clients only.
func (s *Server) PlatformService(clients grpcauth.Allowlist) runtimegrpc.PlatformService {
	return runtimegrpc.PlatformService{
		Name:     runtimev1.InternalToolService_ServiceDesc.ServiceName,
		Clients:  clients,
		Register: func(registrar grpc.ServiceRegistrar) { runtimev1.RegisterInternalToolServiceServer(registrar, s) },
	}
}

// rpcResponse is the JSON-RPC response the MCP endpoint answers.
type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int32  `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// ListTools is tools/list.
func (s *Server) ListTools(ctx context.Context, request *runtimev1.InternalToolListRequestV1) (*runtimev1.InternalToolListResponseV1, error) {
	projectID, path, err := mcpPath(request.GetScope())
	if err != nil {
		return nil, err
	}
	oboToken, err := s.authorizeOBOMetadata(ctx, projectID, "read")
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
	httpRequest, err := s.requestWithOBO(ctx, path, body, "application/json", oboToken)
	if err != nil {
		return nil, err
	}
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serve(ctx, writer, httpRequest); err != nil {
		return nil, err
	}
	if !platformcall.Success(writer.Status()) {
		return nil, refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return nil, status.Errorf(codes.ResourceExhausted, "the tool listing exceeds %d bytes", maxAnswerBytes)
	}
	answer, err := decodeRPC(writer.Body())
	if err != nil {
		return nil, err
	}
	if answer.Error != nil {
		return &runtimev1.InternalToolListResponseV1{Outcome: &runtimev1.InternalToolListResponseV1_Error{Error: rpcError(answer)}}, nil
	}
	return &runtimev1.InternalToolListResponseV1{Outcome: &runtimev1.InternalToolListResponseV1_ResultJson{ResultJson: answer.Result}}, nil
}

// CallTool is tools/call. The endpoint is asked for its event stream: a call
// that admits a run primes the stream (a progress frame here) and answers when
// the run settles; a quick call answers JSON at once.
func (s *Server) CallTool(request *runtimev1.InternalToolCallRequestV1, stream grpc.ServerStreamingServer[runtimev1.InternalToolCallFrameV1]) error {
	ctx := stream.Context()
	projectID, path, err := mcpPath(request.GetScope())
	if err != nil {
		return err
	}
	oboToken, err := s.authorizeOBOMetadata(ctx, projectID, "")
	if err != nil {
		return err
	}
	name := request.GetName()
	if name == "" || len(name) > maxNameBytes || !printable(name) {
		return status.Error(codes.InvalidArgument, "name is not a tool name")
	}
	arguments := json.RawMessage(request.GetArgumentsJson())
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &object); err != nil || object == nil {
		return status.Error(codes.InvalidArgument, "arguments_json is not a JSON object")
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments}})
	if err != nil || len(body) > maxRequestBytes {
		return status.Error(codes.InvalidArgument, "the tool call is too large")
	}
	httpRequest, err := s.requestWithOBO(ctx, path, body, "application/json, text/event-stream", oboToken)
	if err != nil {
		return err
	}
	sender := newSender(func(stage string) error {
		return stream.Send(&runtimev1.InternalToolCallFrameV1{Frame: &runtimev1.InternalToolCallFrameV1_Progress{Progress: &runtimev1.InternalToolProgressV1{Stage: stage}}})
	})
	writer := &eventWriter{header: http.Header{}, admitted: sender.admitted}
	err = s.serveWithKeepalive(ctx, sender, writer, httpRequest)
	if err != nil {
		return err
	}
	if sendErr := sender.err(); sendErr != nil {
		return sendErr
	}
	if !platformcall.Success(writer.status()) {
		return refuse(ctx, writer.status(), writer.body)
	}
	if writer.tooLarge {
		return status.Errorf(codes.ResourceExhausted, "the tool result exceeds %d bytes", maxAnswerBytes)
	}
	raw := writer.message
	if raw == nil {
		if writer.streamed {
			// The stream ended without its answer: the run's observation was
			// cut short (the endpoint writes nothing then). The service
			// answered and the call may have run, so this is a call whose
			// result is unknown, not an outage: Internal, not Unavailable.
			return status.Error(codes.Internal, "the tool call ended without a result")
		}
		raw = writer.body
	}
	answer, err := decodeRPC(raw)
	if err != nil {
		return err
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if answer.Error != nil {
		return stream.Send(&runtimev1.InternalToolCallFrameV1{Frame: &runtimev1.InternalToolCallFrameV1_Error{Error: rpcError(answer)}})
	}
	return stream.Send(&runtimev1.InternalToolCallFrameV1{Frame: &runtimev1.InternalToolCallFrameV1_ResultJson{ResultJson: answer.Result}})
}

// InvokeToolkit is POST /api/v2/elitea_core/test_tool/prompt_lib/{project}/{toolkit}
// with the body shape the investigate grant admits, and nothing more.
func (s *Server) InvokeToolkit(request *runtimev1.InternalToolInvokeRequestV1, stream grpc.ServerStreamingServer[runtimev1.InternalToolInvokeFrameV1]) error {
	ctx := stream.Context()
	projectID, err := projectParam(request.GetProjectId(), "project_id")
	if err != nil {
		return err
	}
	if _, err := s.authorizeOBOMetadata(ctx, projectID, "run"); err != nil {
		return err
	}
	toolkitID, ok := objectids.Param[objectids.ToolkitID](request.GetToolkitId())
	if !ok {
		return status.Error(codes.InvalidArgument, "toolkit_id is not a toolkit id")
	}
	toolkit := toolkitID.String()
	if name := request.GetToolName(); name == "" || len(name) > maxNameBytes || !printable(name) {
		return status.Error(codes.InvalidArgument, "tool_name is not a tool name")
	}
	if len(request.GetRequestId()) > maxNameBytes || !printable(request.GetRequestId()) {
		return status.Error(codes.InvalidArgument, "request_id is not a label")
	}
	params := json.RawMessage(request.GetToolParamsJson())
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(params, &object); err != nil || object == nil {
		return status.Error(codes.InvalidArgument, "tool_params_json is not a JSON object")
	}
	body, err := json.Marshal(map[string]any{
		"request_id":     request.GetRequestId(),
		"tool_name":      request.GetToolName(),
		"tool_params":    params,
		"toolkit_config": map[string]any{"toolkit_id": toolkit},
	})
	if err != nil || len(body) > maxRequestBytes {
		return status.Error(codes.InvalidArgument, "the toolkit call is too large")
	}
	path := "/api/v2/elitea_core/test_tool/prompt_lib/" + projectID.String() + "/" + toolkit
	// InvokeToolkit forwards to /api/v2/elitea_core/test_tool/..., which requires
	// the verified actor/claim bearer rather than Authorization: Bearer eio1.
	httpRequest, err := s.request(ctx, path, body, "application/json")
	if err != nil {
		return err
	}
	sender := newSender(func(stage string) error {
		return stream.Send(&runtimev1.InternalToolInvokeFrameV1{Frame: &runtimev1.InternalToolInvokeFrameV1_Progress{Progress: &runtimev1.InternalToolProgressV1{Stage: stage}}})
	})
	// The route answers once, when the tool is done: the call is admitted as
	// soon as it is handed over, and keeps reporting while it waits.
	if err := sender.admitted(); err != nil {
		return err
	}
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serveWithKeepalive(ctx, sender, writer, httpRequest); err != nil {
		return err
	}
	if sendErr := sender.err(); sendErr != nil {
		return sendErr
	}
	if !platformcall.Success(writer.Status()) {
		return refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return status.Errorf(codes.ResourceExhausted, "the toolkit answer exceeds %d bytes", maxAnswerBytes)
	}
	if !json.Valid(writer.Body()) {
		return status.Error(codes.Internal, "the toolkit answer is not JSON")
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return stream.Send(&runtimev1.InternalToolInvokeFrameV1{Frame: &runtimev1.InternalToolInvokeFrameV1_ResultJson{ResultJson: writer.Body()}})
}

func (s *Server) serveOrchestratorJSON(ctx context.Context, target http.Handler, path string, payload any, out any) error {
	if target == nil {
		return status.Error(codes.FailedPrecondition, "orchestrator capability handler is not configured")
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > maxRequestBytes {
		return status.Error(codes.InvalidArgument, "orchestrator capability request is too large")
	}
	httpRequest, err := s.request(ctx, path, body, "application/json")
	if err != nil {
		return err
	}
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if aborted := platformcall.Serve(target, writer, httpRequest, s.logger); aborted {
		return handlerBroke(ctx)
	}
	if err := platformcall.ContextStatus(ctx); err != nil {
		return err
	}
	if !platformcall.Success(writer.Status()) {
		return refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return status.Errorf(codes.ResourceExhausted, "the orchestrator response exceeds %d bytes", maxAnswerBytes)
	}
	if err := json.Unmarshal(writer.Body(), out); err != nil {
		return status.Error(codes.Internal, "the orchestrator response is not valid JSON")
	}
	return nil
}

// SearchCapabilities searches actor-visible project capabilities for Stage 1 overflow.
func (s *Server) SearchCapabilities(
	ctx context.Context,
	request *runtimev1.SearchCapabilitiesRequestV1,
) (*runtimev1.SearchCapabilitiesResponseV1, error) {
	projectID, err := projectParam(request.GetProjectId(), "project_id")
	if err != nil {
		return nil, err
	}
	if _, err := s.authorizeOBOMetadata(ctx, projectID, "read"); err != nil {
		return nil, err
	}
	path := "/api/v2/elitea_core/orchestrator/capabilities/" + projectID.String() + "/search"
	var dto struct {
		Items []struct {
			ID        objectids.ObjectID `json:"id"`
			VersionID objectids.ObjectID `json:"version_id,omitzero"`
			Kind      string             `json:"kind"`
			Name      string             `json:"name"`
			Tags      []string           `json:"tags"`
			Summary   string             `json:"summary"`
			Trust     string             `json:"trust"`
		} `json:"items"`
		TotalMatching uint32 `json:"total_matching"`
		Note          string `json:"note"`
	}
	payload := map[string]any{
		"query": request.GetQuery(),
		"kinds": request.GetKinds(),
		"tags":  request.GetTags(),
		"limit": request.GetLimit(),
	}
	if err := s.serveOrchestratorJSON(ctx, s.handler, path, payload, &dto); err != nil {
		return nil, err
	}
	items := make([]*runtimev1.CapabilityIndexEntryV1, 0, len(dto.Items))
	for _, entry := range dto.Items {
		items = append(items, &runtimev1.CapabilityIndexEntryV1{
			Id:        entry.ID.String(),
			VersionId: idText(entry.VersionID),
			Kind:      entry.Kind,
			Name:      entry.Name,
			Tags:      entry.Tags,
			Summary:   entry.Summary,
			Trust:     entry.Trust,
		})
	}
	return &runtimev1.SearchCapabilitiesResponseV1{
		Items:         items,
		TotalMatching: dto.TotalMatching,
		Note:          dto.Note,
	}, nil
}

// DescribeCapability retrieves bounded Stage 2 capability metadata.
func (s *Server) DescribeCapability(
	ctx context.Context,
	request *runtimev1.DescribeCapabilityRequestV1,
) (*runtimev1.DescribeCapabilityResponseV1, error) {
	projectID, err := projectParam(request.GetProjectId(), "project_id")
	if err != nil {
		return nil, err
	}
	capabilityID, versionID, err := capabilityParam(request.GetId(), request.GetVersionId())
	if err != nil {
		return nil, err
	}
	if request.GetKind() == "" {
		return nil, status.Error(codes.InvalidArgument, "project_id, kind, and id are required")
	}
	if _, err := s.authorizeOBOMetadata(ctx, projectID, "read"); err != nil {
		return nil, err
	}
	path := "/api/v2/elitea_core/orchestrator/capabilities/" + projectID.String() + "/describe"
	var dto struct {
		ID        objectids.ObjectID `json:"id"`
		VersionID objectids.ObjectID `json:"version_id,omitzero"`
		Kind      string             `json:"kind"`
		Name      string             `json:"name"`
		Trust     string             `json:"trust"`
		SpecJSON  json.RawMessage    `json:"spec_json"`
		Truncated bool               `json:"truncated"`
	}
	payload := map[string]any{
		"kind":       request.GetKind(),
		"id":         capabilityID.String(),
		"version_id": versionID,
	}
	if err := s.serveOrchestratorJSON(ctx, s.handler, path, payload, &dto); err != nil {
		return nil, err
	}
	return &runtimev1.DescribeCapabilityResponseV1{
		Id:        dto.ID.String(),
		VersionId: idText(dto.VersionID),
		Kind:      dto.Kind,
		Name:      dto.Name,
		Trust:     dto.Trust,
		SpecJson:  nonNullJSONBytes(dto.SpecJSON),
		Truncated: dto.Truncated,
	}, nil
}

// AdmitDelegatedLaunch enforces Stage 3 delegated launch authorization & composition checks.
func (s *Server) AdmitDelegatedLaunch(
	ctx context.Context,
	request *runtimev1.AdmitDelegatedLaunchRequestV1,
) (*runtimev1.AdmitDelegatedLaunchResponseV1, error) {
	projectID, err := projectParam(request.GetProjectId(), "project_id")
	if err != nil {
		return nil, err
	}
	capabilityID, versionID, err := capabilityParam(request.GetId(), request.GetVersionId())
	if err != nil {
		return nil, err
	}
	if request.GetKind() == "" {
		return nil, status.Error(codes.InvalidArgument, "project_id, kind, and id are required")
	}
	if _, err := s.authorizeOBOMetadata(ctx, projectID, "run"); err != nil {
		return nil, err
	}
	path := "/api/v2/elitea_core/orchestrator/capabilities/" + projectID.String() + "/admit_launch"
	var dto struct {
		Admitted               bool               `json:"admitted"`
		RefusalCode            string             `json:"refusal_code"`
		RefusalMessage         string             `json:"refusal_message"`
		ApplicationID          objectids.ObjectID `json:"application_id,omitzero"`
		VersionID              objectids.ObjectID `json:"version_id,omitzero"`
		Kind                   string             `json:"kind"`
		Name                   string             `json:"name"`
		FrozenApplicationJSON  json.RawMessage    `json:"frozen_application_json"`
		GrantJSON              json.RawMessage    `json:"grant_json"`
		RequiredToolkitTypes   []string           `json:"required_toolkit_types"`
		RequiredDataClasses    []string           `json:"required_data_classes"`
		LaunchID               string             `json:"launch_id"`
		LaunchDigestSHA256     string             `json:"launch_digest_sha256"`
		DefinitionSHA256       string             `json:"definition_sha256"`
		AdmittedDepth          uint32             `json:"admitted_depth"`
		DurableThreadSupported bool               `json:"durable_thread_supported"`
	}
	payload := map[string]any{
		"parent_execution_id": request.GetParentExecutionId(),
		"parent_generation":   request.GetParentGeneration(),
		"kind":                request.GetKind(),
		"id":                  capabilityID.String(),
		"version_id":          versionID,
		"active_ancestor_ids": request.GetActiveAncestorIds(),
		"current_depth":       request.GetCurrentDepth(),
	}
	if claimID := request.GetClaimId(); claimID != "" {
		payload["claim_id"] = claimID
	}
	if fenceToken := request.GetFenceToken(); len(fenceToken) > 0 {
		payload["fence_token"] = fenceToken
	}
	if parentLaunchID := request.GetParentLaunchId(); parentLaunchID != "" {
		payload["parent_launch_id"] = parentLaunchID
	}
	if callID := request.GetCallId(); callID != "" {
		payload["call_id"] = callID
	}
	if batchEventID := request.GetBatchEventId(); batchEventID != "" {
		payload["batch_event_id"] = batchEventID
	}
	if ordinal := request.GetOrdinal(); ordinal != 0 {
		payload["ordinal"] = ordinal
	}
	if argumentsSHA256 := request.GetArgumentsSha256(); argumentsSHA256 != "" {
		payload["arguments_sha256"] = argumentsSHA256
	}
	if request.GetDiscoveryFloorSupported() {
		payload["discovery_floor_supported"] = true
	}
	if err := s.serveOrchestratorJSON(ctx, s.admitHandler, path, payload, &dto); err != nil {
		return nil, err
	}
	return &runtimev1.AdmitDelegatedLaunchResponseV1{
		Admitted:               dto.Admitted,
		RefusalCode:            dto.RefusalCode,
		RefusalMessage:         dto.RefusalMessage,
		ApplicationId:          idText(dto.ApplicationID),
		VersionId:              idText(dto.VersionID),
		Kind:                   dto.Kind,
		Name:                   dto.Name,
		FrozenApplicationJson:  nonNullJSONBytes(dto.FrozenApplicationJSON),
		GrantJson:              nonNullJSONBytes(dto.GrantJSON),
		RequiredToolkitTypes:   dto.RequiredToolkitTypes,
		RequiredDataClasses:    dto.RequiredDataClasses,
		LaunchId:               dto.LaunchID,
		LaunchDigestSha256:     dto.LaunchDigestSHA256,
		DefinitionSha256:       dto.DefinitionSHA256,
		AdmittedDepth:          dto.AdmittedDepth,
		DurableThreadSupported: dto.DurableThreadSupported,
	}, nil
}

// ReadSkillFile reads a bounded verified slice of a frozen skill package file
// strictly over mTLS gRPC against the turn's manifest_sha256.
func (s *Server) ReadSkillFile(
	ctx context.Context,
	request *runtimev1.ReadSkillFileRequestV1,
) (*runtimev1.ReadSkillFileResponseV1, error) {
	if s.skillFileHandler == nil {
		return nil, status.Error(codes.FailedPrecondition, "skill file read handler is not configured")
	}
	projectID, projectOK := objectids.Param[objectids.ProjectID](request.GetProjectId())
	skillID, skillOK := objectids.Param[objectids.SkillID](request.GetSkillId())
	skillVersionID, versionOK := objectids.Param[objectids.SkillVersionID](request.GetSkillVersionId())
	if !projectOK || !skillOK || !versionOK {
		return nil, status.Error(codes.InvalidArgument, "project_id, skill_id, and skill_version_id must be GUIDs")
	}
	manifest := strings.TrimSpace(request.GetManifestSha256())
	if len(manifest) != 64 || !isHexSHA256(manifest) {
		return nil, status.Error(codes.InvalidArgument, "manifest_sha256 must be a 64-character lowercase hex SHA-256")
	}
	rawPath := strings.TrimSpace(request.GetPath())
	cleanPath, err := cleanRelativePath(rawPath)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	q := url.Values{}
	q.Set("manifest_sha256", manifest)
	if request.GetOffsetBytes() > 0 {
		q.Set("offset_bytes", strconv.FormatUint(request.GetOffsetBytes(), 10))
	}
	if request.GetMaxBytes() > 0 {
		q.Set("max_bytes", strconv.FormatUint(uint64(request.GetMaxBytes()), 10))
	}
	if request.GetAllowBinary() {
		q.Set("allow_binary", "1")
	}
	fullPath := "/api/v2/elitea_core/skill_file_internal/prompt_lib/" +
		projectID.String() + "/" + skillID.String() + "/" + skillVersionID.String() + "/" +
		cleanPath
	httpRequest, err := platformcall.NewRequest(ctx, http.MethodGet, fullPath, q, nil)
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Accept", "application/json")
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if aborted := platformcall.Serve(s.skillFileHandler, writer, httpRequest, s.logger); aborted {
		return nil, handlerBroke(ctx)
	}
	if ctxErr := platformcall.ContextStatus(ctx); ctxErr != nil {
		return nil, ctxErr
	}
	if !platformcall.Success(writer.Status()) {
		return nil, refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return nil, status.Errorf(codes.ResourceExhausted, "the skill file response exceeds %d bytes", maxAnswerBytes)
	}
	var dto struct {
		Path           string `json:"path"`
		ManifestSHA256 string `json:"manifest_sha256"`
		FileSHA256     string `json:"file_sha256"`
		ContentType    string `json:"content_type"`
		IsText         bool   `json:"is_text"`
		TotalSizeBytes uint64 `json:"total_size_bytes"`
		OffsetBytes    uint64 `json:"offset_bytes"`
		ContentBase64  string `json:"content_base64"`
		EOF            bool   `json:"eof"`
		Truncated      bool   `json:"truncated"`
	}
	if err := json.Unmarshal(writer.Body(), &dto); err != nil {
		return nil, status.Error(codes.Internal, "the skill file response is not valid JSON")
	}
	decodedContent, err := base64.StdEncoding.DecodeString(dto.ContentBase64)
	if err != nil {
		return nil, status.Error(codes.Internal, "the skill file response carries invalid base64 content")
	}
	return &runtimev1.ReadSkillFileResponseV1{
		Path:           dto.Path,
		ManifestSha256: dto.ManifestSHA256,
		FileSha256:     dto.FileSHA256,
		ContentType:    dto.ContentType,
		IsText:         dto.IsText,
		TotalSizeBytes: dto.TotalSizeBytes,
		OffsetBytes:    dto.OffsetBytes,
		Content:        decodedContent,
		Eof:            dto.EOF,
		Truncated:      dto.Truncated,
	}, nil
}

// SearchSkills searches the project skills the person of the run's bearer can
// read, by name and description, for list_skills (#3656). It runs the
// internal-only search route in process, with the bearer's own project
// permission check; the route holds the catalogue's exclusions.
func (s *Server) SearchSkills(
	ctx context.Context,
	request *runtimev1.SearchSkillsRequestV1,
) (*runtimev1.SearchSkillsResponseV1, error) {
	if s.skillFileHandler == nil {
		return nil, status.Error(codes.FailedPrecondition, "skill search handler is not configured")
	}
	projectID, err := projectParam(request.GetProjectId(), "project_id")
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(request.GetQuery())
	if len(query) > projectskills.SearchMaxQueryBytes {
		return nil, status.Errorf(codes.InvalidArgument, "query is longer than %d bytes", projectskills.SearchMaxQueryBytes)
	}
	values := url.Values{}
	if query != "" {
		values.Set("query", query)
	}
	httpRequest, err := platformcall.NewRequest(ctx, http.MethodGet,
		"/api/v2/elitea_core/skill_search_internal/prompt_lib/"+projectID.String(), values, nil)
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Accept", "application/json")
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if aborted := platformcall.Serve(s.skillFileHandler, writer, httpRequest, s.logger); aborted {
		return nil, handlerBroke(ctx)
	}
	if ctxErr := platformcall.ContextStatus(ctx); ctxErr != nil {
		return nil, ctxErr
	}
	if !platformcall.Success(writer.Status()) {
		return nil, refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return nil, status.Errorf(codes.ResourceExhausted, "the skill search response exceeds %d bytes", maxAnswerBytes)
	}
	var dto struct {
		Skills []struct {
			SkillID        objectids.SkillID        `json:"skill_id"`
			SkillVersionID objectids.SkillVersionID `json:"skill_version_id"`
			Name           string                   `json:"name"`
			Description    string                   `json:"description"`
			ArgumentHint   string                   `json:"argument_hint"`
		} `json:"skills"`
		TotalMatching uint32 `json:"total_matching"`
		Capped        bool   `json:"capped"`
	}
	if err := json.Unmarshal(writer.Body(), &dto); err != nil {
		return nil, status.Error(codes.Internal, "the skill search response is not valid JSON")
	}
	entries := make([]*runtimev1.SkillSearchEntryV1, 0, len(dto.Skills))
	for _, skill := range dto.Skills {
		entries = append(entries, &runtimev1.SkillSearchEntryV1{
			SkillId: skill.SkillID.String(), SkillVersionId: skill.SkillVersionID.String(),
			Name: skill.Name, Description: skill.Description, ArgumentHint: skill.ArgumentHint,
		})
	}
	return &runtimev1.SearchSkillsResponseV1{Skills: entries, TotalMatching: dto.TotalMatching, Capped: dto.Capped}, nil
}

func isHexSHA256(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func cleanRelativePath(raw string) (string, error) {
	if raw == "" || len(raw) > 1024 || strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\\') ||
		strings.ContainsRune(raw, '\x00') || strings.ContainsAny(raw, "\r\n\u2028\u2029?#") {
		return "", errors.New("invalid skill file path")
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") ||
		strings.Contains(lower, "%2e") || strings.Contains(lower, "%3f") || strings.Contains(lower, "%23") {
		return "", errors.New("encoded path separators are forbidden")
	}
	segments := strings.Split(raw, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("path traversal or empty segment is forbidden")
		}
	}
	return raw, nil
}

// request builds one in-process POST.
func (s *Server) request(ctx context.Context, path string, body []byte, accept string) (*http.Request, error) {
	return s.requestWithOBO(ctx, path, body, accept, "")
}

func (s *Server) requestWithOBO(ctx context.Context, path string, body []byte, accept, oboToken string) (*http.Request, error) {
	request, err := platformcall.NewRequest(ctx, http.MethodPost, path, nil, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if oboToken != "" {
		request.Header.Set("Authorization", "Bearer "+oboToken)
	}
	request.ContentLength = int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", accept)
	return request, nil
}

func extractOBOToken(ctx context.Context) (string, error) {
	var headerOBO string
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		vals := md.Get("x-elitea-internal-obo")
		if len(vals) > 1 {
			return "", status.Error(codes.PermissionDenied, "conflicting internal OBO token headers")
		}
		if len(vals) == 1 {
			headerOBO = strings.TrimSpace(vals[0])
			if headerOBO == "" {
				return "", status.Error(codes.PermissionDenied, "empty internal OBO token header")
			}
		}
	}
	if bearer, err := grpcauth.BearerToken(ctx); err == nil && strings.HasPrefix(bearer, "eio1.") {
		if headerOBO != "" && headerOBO != bearer {
			return "", status.Error(codes.PermissionDenied, "conflicting internal OBO token header and bearer")
		}
		return bearer, nil
	}
	return headerOBO, nil
}

func (s *Server) authorizeOBOMetadata(ctx context.Context, projectID objectids.ProjectID, requiredOp string) (string, error) {
	token, err := extractOBOToken(ctx)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", nil
	}
	if s.oboValidator == nil {
		return "", status.Error(codes.PermissionDenied, "internal OBO verifier is not configured")
	}
	if err := s.oboValidator.ValidateOBOGRPC(ctx, token, projectID, requiredOp); err != nil {
		if errors.Is(err, auth.ErrCredentialValidationUnavailable) {
			return "", status.Error(codes.Unavailable, "internal OBO liveness store unavailable")
		}
		return "", status.Error(codes.PermissionDenied, "internal OBO token rejected")
	}
	return token, nil
}

// handlerBroke is the status of a call whose in-process handler aborted (a
// panic): the call's own context status when the caller went away, else
// Internal. A handler that broke is an action that failed with an unknown
// result, never an outage: Unavailable is for the service not answering
// (#4391), and the worker words the two differently. Every RPC that serves a
// handler in process answers an abort through this one function. The panic
// text stays in the log.
func handlerBroke(ctx context.Context) error {
	if err := platformcall.ContextStatus(ctx); err != nil {
		return err
	}
	return status.Error(codes.Internal, "the tool call failed")
}

func (s *Server) serve(ctx context.Context, writer http.ResponseWriter, request *http.Request) error {
	if aborted := platformcall.Serve(s.handler, writer, request, s.logger); aborted {
		return handlerBroke(ctx)
	}
	return platformcall.ContextStatus(ctx)
}

// serveWithKeepalive serves the request while, once the call is admitted, a
// "running" progress frame goes out every keepaliveInterval.
func (s *Server) serveWithKeepalive(ctx context.Context, sender *sender, writer http.ResponseWriter, request *http.Request) error {
	done := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		ticker := time.NewTicker(keepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				sender.running()
			}
		}
	}()
	err := s.serve(ctx, writer, request)
	close(done)
	wait.Wait()
	return err
}

// sender serialises a stream's progress frames with its final frame.
type sender struct {
	mu       sync.Mutex
	send     func(stage string) error
	started  bool
	firstErr error
}

func newSender(send func(string) error) *sender { return &sender{send: send} }

func (s *sender) admitted() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.firstErr != nil {
		return s.firstErr
	}
	s.started = true
	s.firstErr = s.send(StageAdmitted)
	return s.firstErr
}

func (s *sender) running() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.firstErr != nil {
		return
	}
	s.firstErr = s.send(StageRunning)
}

func (s *sender) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstErr
}

// eventWriter reads the MCP endpoint's answer: JSON, or an event stream
// whose priming event admits the call and whose `message` event is the
// answer.
type eventWriter struct {
	header   http.Header
	admitted func() error

	code     int
	streamed bool
	pending  []byte
	body     []byte
	message  []byte
	tooLarge bool
}

func (w *eventWriter) Header() http.Header { return w.header }

func (w *eventWriter) WriteHeader(code int) {
	if w.code != 0 || (code >= 100 && code <= 199) {
		return
	}
	w.code = code
	w.streamed = platformcall.Success(code) && strings.HasPrefix(strings.ToLower(w.header.Get("Content-Type")), "text/event-stream")
}

func (w *eventWriter) status() int {
	if w.code == 0 {
		return http.StatusOK
	}
	return w.code
}

func (w *eventWriter) Write(data []byte) (int, error) {
	if w.code == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if !w.streamed {
		limit := maxAnswerBytes
		if !platformcall.Success(w.code) {
			limit = maxRefusalBytes
		}
		room := limit - len(w.body)
		if len(data) > room {
			if platformcall.Success(w.code) {
				w.tooLarge = true
				return 0, errors.New("internaltoolgrpc: the answer is too large")
			}
			w.body = append(w.body, data[:max(room, 0)]...)
			return len(data), nil
		}
		w.body = append(w.body, data...)
		return len(data), nil
	}
	w.pending = append(w.pending, data...)
	if len(w.pending) > maxAnswerBytes {
		w.tooLarge = true
		return 0, errors.New("internaltoolgrpc: the event is too large")
	}
	for {
		end := bytes.Index(w.pending, []byte("\n\n"))
		if end < 0 {
			return len(data), nil
		}
		event := w.pending[:end]
		w.pending = w.pending[end+2:]
		if err := w.event(event); err != nil {
			return 0, err
		}
	}
}

// event handles one server-sent event.
func (w *eventWriter) event(event []byte) error {
	var kind string
	var data [][]byte
	for _, line := range bytes.Split(event, []byte("\n")) {
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			kind = string(value)
		case "data":
			data = append(data, value)
		}
	}
	payload := bytes.Join(data, []byte("\n"))
	if kind == "message" && len(payload) > 0 {
		w.message = append([]byte(nil), payload...)
		return nil
	}
	// The priming event (a resume cursor and no data): the run is admitted
	// and being observed.
	return w.admitted()
}

// Flush is a no-op: events are handled as they are written.
func (w *eventWriter) Flush() {}

func decodeRPC(raw []byte) (rpcResponse, error) {
	var answer rpcResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		return rpcResponse{}, status.Error(codes.Internal, "the MCP answer is not JSON-RPC")
	}
	if answer.Error == nil && len(answer.Result) == 0 {
		return rpcResponse{}, status.Error(codes.Internal, "the MCP answer carries neither a result nor an error")
	}
	return answer, nil
}

func rpcError(answer rpcResponse) *runtimev1.InternalToolRpcErrorV1 {
	return &runtimev1.InternalToolRpcErrorV1{Code: answer.Error.Code, Message: answer.Error.Message}
}

func refuse(ctx context.Context, httpStatus int, body []byte) error {
	if len(body) > maxRefusalBytes {
		body = body[:maxRefusalBytes]
	}
	refusal := &runtimev1.InternalToolRefusalV1{HttpStatus: int32(httpStatus), Body: body} //nolint:gosec // an HTTP status fits
	return platformcall.Refuse(ctx, RefusalTrailer, httpStatus, refusal, "internal tool call")
}

// mcpPath is /app/{project}/mcp[/{scope}]. The scope stays a relative path of
// non-empty segments; the endpoint applies its own category rules.
func mcpPath(scope *runtimev1.InternalToolScopeV1) (objectids.ProjectID, string, error) {
	projectID, err := projectParam(scope.GetProjectId(), "scope.project_id")
	if err != nil {
		return objectids.ProjectID{}, "", err
	}
	path := "/app/" + projectID.String() + "/mcp"
	tail := scope.GetScope()
	if tail == "" {
		return projectID, path, nil
	}
	if len(tail) > maxNameBytes || !printable(tail) || strings.ContainsAny(tail, "\\?#%") {
		return objectids.ProjectID{}, "", status.Error(codes.InvalidArgument, "scope.scope is not an MCP scope")
	}
	for _, segment := range strings.Split(tail, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return objectids.ProjectID{}, "", status.Error(codes.InvalidArgument, "scope.scope is not an MCP scope")
		}
	}
	return projectID, path + "/" + tail, nil
}

// projectParam reads a project id the caller sent as text: the canonical GUID
// and nothing else. A number, other text and the nil GUID are refused.
func projectParam(text, field string) (objectids.ProjectID, error) {
	id, ok := objectids.Param[objectids.ProjectID](text)
	if !ok {
		return objectids.ProjectID{}, status.Error(codes.InvalidArgument, field+" must be the GUID of a project")
	}
	return id, nil
}

// capabilityParam reads the id of an application or a skill and, when it is
// given, the id of its version, both as canonical GUID text. The version is
// empty for the latest one, never the nil GUID.
func capabilityParam(id, version string) (objectids.ObjectID, string, error) {
	capability, ok := objectids.Param[objectids.ObjectID](id)
	if !ok {
		return objectids.ObjectID{}, "", status.Error(codes.InvalidArgument, "id must be the GUID of an application or a skill")
	}
	if version == "" {
		return capability, "", nil
	}
	versionID, ok := objectids.Param[objectids.ObjectID](version)
	if !ok {
		return objectids.ObjectID{}, "", status.Error(codes.InvalidArgument, "version_id must be empty or the GUID of a version")
	}
	return capability, versionID.String(), nil
}

// idText is the canonical GUID text of an id, and the empty string for none.
func idText(id interface {
	IsZero() bool
	String() string
},
) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

func printable(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func nonNullJSONBytes(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}
