package internaltoolgrpc

// The worker → provider bridge (#3992): ListProviderTools and
// InvokeProviderTool let an agent or a normal chat use a provider toolkit
// (DeepWiki's `wikis_query`, Inventory's `inventory_search`, any provider's
// agent-facing toolkit a facade serves).
//
// NOTHING HERE DECIDES ACCESS. Like the other RPCs of this service, each step
// is the request the web app makes, run in process through the public handler
// with the caller's bearer:
//
//  1. GET  /api/v2/elitea_core/tool/prompt_lib/{project}/{toolkit}: the
//     toolkit row, read as the caller; it must belong to the project.
//  2. GET  /api/v2/elitea_core/toolkits/prompt_lib/{project} (listing only):
//     the type catalogue the caller sees, after type policy and guardrails.
//  3. POST the facade's invoke route, then GET its invocation route until the
//     invocation ends: the facade's authentication, per-project permission,
//     provider admission, reference expansion, egress check and callback
//     grant, which is minted for the URL's project and so bills the
//     provider's model spend to the conversation's project.
//
// The toolkit's settings are read by the platform and handed to the facade,
// which expands their references to material only on the provider hop: no
// credential reaches the worker or the model.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/platformcall"
)

// ProviderFacade is one provider facade the bridge may route to.
type ProviderFacade struct {
	// InvokePath and InvocationPath are the facade's route patterns:
	// {project_id}, {toolkit_name} and {tool_name}, and {invocation_id} on
	// the second (internal/api/v2/deepwiki, internal/api/v2/inventory).
	InvokePath, InvocationPath string
	// Types are the toolkit types agents and chats may run through this
	// facade. A type no facade lists is refused: the list is the allowlist.
	Types []string
	// ReadOnlyTools names, per type, the tools known to only read: the
	// worker may run them without a confirmation and in parallel. A tool
	// the provider adds later is treated as one that may act until it is
	// named here.
	ReadOnlyTools map[string][]string
	// AgentTools narrows, per type, the tools agents and chats get at all
	// (#4015): a type named here lists and runs only these, whatever the
	// toolkit selects. `wiki_query` keeps delete_wiki out this way. A type
	// not named here offers every tool its catalogue entry offers.
	AgentTools map[string][]string
}

// GovernedRefusalCode is ADR-0039's named refusal, which a governed run's
// call of a tool off the governed allowlist answers with (the code the
// worker's left-out toolkit notice carries for the same case).
const GovernedRefusalCode = "toolkit_not_governable"

// governedProviderTools is the governed allowlist (#4015, ADR-0039 A1.6):
// the only provider tools a governed run's token may list or call. Each
// reads derived, pre-indexed, project-scoped data the toolkit owner
// authorised at index time, resolves no credential and calls no model.
// Everything else (ask, deep_research, investigate, read_file, Inventory's
// search_code and get_entity_content, read_source, every wiki_query tool, a
// tool added later) is refused on a governed run.
var governedProviderTools = map[string][]string{
	"inventory_search": {
		"search_knowledge_graph", "get_entity_details", "get_related_entities", "query_graph", "list_entity_types",
		"get_index_status",
	},
	"wikis_query": {"search_wiki", "read_wiki_page", "search_code"},
}

// GovernedProviderTools is a copy of the governed allowlist, by type.
func GovernedProviderTools() map[string][]string {
	copied := make(map[string][]string, len(governedProviderTools))
	for toolkitType, tools := range governedProviderTools {
		copied[toolkitType] = slices.Clone(tools)
	}
	return copied
}

// WithGovernedProviderHandler attaches the handler the bridge serves a
// governed run's calls on: the toolkit row and type catalogue reads and the
// provider facades, each admitting the run token for AudienceProviderTools
// in the token's own project. It is not the public handler, which refuses
// that token on every route.
func (s *Server) WithGovernedProviderHandler(handler http.Handler) *Server {
	s.governedProviders = handler
	return s
}

// providerHandlerKey carries the handler one provider RPC serves its
// in-process requests on.
type providerHandlerKey struct{}

// governedCall reports whether the call's bearer is a governed run's token.
func governedCall(ctx context.Context) bool {
	bearer, err := grpcauth.BearerToken(ctx)
	return err == nil && runtoken.HasPrefix(bearer)
}

// withProviderHandler picks the handler for one provider RPC: the governed
// one for a run token, the public one otherwise.
func (s *Server) withProviderHandler(ctx context.Context) (context.Context, error) {
	if !governedCall(ctx) {
		return context.WithValue(ctx, providerHandlerKey{}, s.handler), nil
	}
	if s.governedProviders == nil {
		return nil, status.Error(codes.PermissionDenied, GovernedRefusalCode+": this deployment serves no provider tool to a governed run")
	}
	return context.WithValue(ctx, providerHandlerKey{}, s.governedProviders), nil
}

// providerHandler is the handler withProviderHandler chose; the public one
// when none was chosen.
func (s *Server) providerHandler(ctx context.Context) http.Handler {
	if handler, ok := ctx.Value(providerHandlerKey{}).(http.Handler); ok && handler != nil {
		return handler
	}
	return s.handler
}

// governedMay reports whether a governed run may run tool of toolkitType.
func governedMay(toolkitType, tool string) bool {
	return slices.Contains(governedProviderTools[toolkitType], tool)
}

// agentMay reports whether the facade lets agents run tool of toolkitType.
func (f *ProviderFacade) agentMay(toolkitType, tool string) bool {
	allowed, narrowed := f.AgentTools[toolkitType]
	return !narrowed || slices.Contains(allowed, tool)
}

// readOnly reports whether the facade marks tool of toolkitType read-only.
func (f *ProviderFacade) readOnly(toolkitType, tool string) bool {
	return slices.Contains(f.ReadOnlyTools[toolkitType], tool)
}

// providerPollInterval is how often a running invocation is polled, and
// providerMaxWait how long one call may run before it is cancelled.
// Variables so tests can shorten them.
var (
	providerPollInterval = time.Second
	providerMaxWait      = 30 * time.Minute
)

const (
	// maxProviderResultBytes bounds the answer one tool call returns.
	maxProviderResultBytes = 512 << 10
	// providerCancelTimeout bounds the cancel sent when the caller goes away.
	providerCancelTimeout = 10 * time.Second
	// providerEmptyGrace is how many polls an empty `Completed` result is
	// polled again before it is taken as the answer: a provider that marks
	// an invocation completed a moment before it stores the result.
	providerEmptyGrace = 3
)

// WithProviderFacades attaches the facades the bridge routes to. Without
// any, both provider RPCs answer FailedPrecondition.
func (s *Server) WithProviderFacades(facades ...ProviderFacade) *Server {
	s.providers = append(s.providers, facades...)
	return s
}

// facadeFor is the facade that serves toolkitType to agents, or nil.
func (s *Server) facadeFor(toolkitType string) *ProviderFacade {
	for index := range s.providers {
		if slices.Contains(s.providers[index].Types, toolkitType) {
			return &s.providers[index]
		}
	}
	return nil
}

// providerToolkit is the toolkit row as the toolkit route answers it.
type providerToolkit struct {
	Type          string         `json:"type"`
	Settings      map[string]any `json:"settings"`
	ToolkitConfig map[string]any `json:"toolkit_config"`
}

// settings are the stored settings: `settings`, or `toolkit_config` when
// the row carries its settings there.
//
// The read marks a value it does not serve. A facade gets the setting absent:
// the mark is no value.
func (t providerToolkit) settings() map[string]any {
	stored := t.Settings
	if len(stored) == 0 {
		stored = t.ToolkitConfig
	}
	settings, _ := toolkitexport.DropWithheld(stored, "", map[string]bool{}).(map[string]any)
	return settings
}

// selected reports whether the toolkit's stored selection admits tool; an
// empty selection admits every tool, as everywhere else.
func (t providerToolkit) selected(tool string) bool {
	raw, _ := t.settings()["selected_tools"].([]any)
	if len(raw) == 0 {
		return true
	}
	for _, name := range raw {
		if name == tool {
			return true
		}
	}
	return false
}

// validToolkitID is a positive decimal id in canonical form.
func validToolkitID(toolkit string) bool {
	id, err := strconv.ParseInt(toolkit, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == toolkit
}

// readProviderToolkit reads the toolkit as the caller and finds its facade.
func (s *Server) readProviderToolkit(ctx context.Context, projectID objectids.ProjectID, toolkitID string) (providerToolkit, *ProviderFacade, error) {
	if len(s.providers) == 0 {
		return providerToolkit{}, nil, status.Error(codes.FailedPrecondition, "no provider facade is served in this deployment")
	}
	if projectID <= 0 {
		return providerToolkit{}, nil, status.Error(codes.InvalidArgument, "project_id must be positive")
	}
	if !validToolkitID(toolkitID) {
		return providerToolkit{}, nil, status.Error(codes.InvalidArgument, "toolkit_id is not a toolkit id")
	}
	path := "/api/v2/elitea_core/tool/prompt_lib/" + strconv.FormatInt(projectID.Int64(), 10) + "/" + toolkitID
	body, err := s.get(ctx, path, "toolkit read")
	if err != nil {
		return providerToolkit{}, nil, err
	}
	var toolkit providerToolkit
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(&toolkit); err != nil {
		return providerToolkit{}, nil, status.Error(codes.Internal, "the toolkit answer is not JSON")
	}
	facade := s.facadeFor(toolkit.Type)
	if facade == nil {
		return providerToolkit{}, nil, status.Error(codes.FailedPrecondition, "the toolkit is not a provider toolkit agents may run")
	}
	return toolkit, facade, nil
}

// serveProvider is serve on the handler the RPC chose (providerHandler).
func (s *Server) serveProvider(ctx context.Context, writer http.ResponseWriter, request *http.Request) error {
	if aborted := platformcall.Serve(s.providerHandler(ctx), writer, request, s.logger); aborted {
		return handlerBroke(ctx)
	}
	return platformcall.ContextStatus(ctx)
}

// get serves one in-process GET and answers its body, or the refusal.
func (s *Server) get(ctx context.Context, path, what string) ([]byte, error) {
	request, err := platformcall.NewRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serveProvider(ctx, writer, request); err != nil {
		return nil, err
	}
	if !platformcall.Success(writer.Status()) {
		return nil, refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return nil, status.Errorf(codes.ResourceExhausted, "the %s exceeds %d bytes", what, maxAnswerBytes)
	}
	return writer.Body(), nil
}

// ListProviderTools answers the toolkit's tools from the caller's catalogue.
func (s *Server) ListProviderTools(ctx context.Context, request *runtimev1.ProviderToolListRequestV1) (*runtimev1.ProviderToolListResponseV1, error) {
	if _, err := s.authorizeOBOMetadata(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), "read"); err != nil {
		return nil, err
	}
	ctx, err := s.withProviderHandler(ctx)
	if err != nil {
		return nil, err
	}
	governed := governedCall(ctx)
	toolkit, facade, err := s.readProviderToolkit(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), request.GetToolkitId())
	if err != nil {
		return nil, err
	}
	selection, err := s.catalogueTools(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), toolkit.Type)
	if err != nil {
		return nil, err
	}
	tools := make([]*runtimev1.ProviderToolV1, 0, len(selection.Items.Enum))
	for _, name := range selection.Items.Enum {
		schema, ok := selection.ArgsSchemas[name]
		if !ok || !toolkit.selected(name) || !facade.agentMay(toolkit.Type, name) ||
			(governed && !governedMay(toolkit.Type, name)) {
			continue
		}
		var described struct {
			Description string `json:"description"`
		}
		_ = json.Unmarshal(schema, &described)
		tools = append(tools, &runtimev1.ProviderToolV1{
			Name: name, Description: described.Description, InputSchemaJson: schema,
			ReadOnly: facade.readOnly(toolkit.Type, name),
		})
	}
	return &runtimev1.ProviderToolListResponseV1{ToolkitType: toolkit.Type, Tools: tools}, nil
}

// catalogueSelection is one type's tools in the caller's type catalogue.
type catalogueSelection struct {
	Items struct {
		Enum []string `json:"enum"`
	} `json:"items"`
	ArgsSchemas map[string]json.RawMessage `json:"args_schemas"`
}

// offers reports whether the catalogue offers tool with an argument schema.
func (c catalogueSelection) offers(tool string) bool {
	_, schema := c.ArgsSchemas[tool]
	return schema && slices.Contains(c.Items.Enum, tool)
}

// catalogueTools reads the type's tools from the catalogue the caller sees,
// after the deployment's type policy and guardrails. A type the catalogue
// does not list is hidden from the caller: PermissionDenied.
func (s *Server) catalogueTools(ctx context.Context, projectID objectids.ProjectID, toolkitType string) (catalogueSelection, error) {
	body, err := s.get(ctx, "/api/v2/elitea_core/toolkits/prompt_lib/"+strconv.FormatInt(projectID.Int64(), 10), "type catalogue")
	if err != nil {
		return catalogueSelection{}, err
	}
	var catalogue map[string]struct {
		Properties struct {
			SelectedTools catalogueSelection `json:"selected_tools"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &catalogue); err != nil {
		return catalogueSelection{}, status.Error(codes.Internal, "the type catalogue is not JSON")
	}
	entry, found := catalogue[toolkitType]
	if !found {
		return catalogueSelection{}, status.Error(codes.PermissionDenied, "the toolkit type is not available to the caller")
	}
	return entry.Properties.SelectedTools, nil
}

// InvokeProviderTool starts the invocation through the facade, then polls it.
func (s *Server) InvokeProviderTool(request *runtimev1.ProviderToolInvokeRequestV1, stream grpc.ServerStreamingServer[runtimev1.ProviderToolInvokeFrameV1]) error {
	ctx := stream.Context()
	if _, err := s.authorizeOBOMetadata(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), "run"); err != nil {
		return err
	}
	sender := newSender(func(stage string) error {
		return stream.Send(&runtimev1.ProviderToolInvokeFrameV1{Frame: &runtimev1.ProviderToolInvokeFrameV1_Progress{Progress: &runtimev1.InternalToolProgressV1{Stage: stage}}})
	})
	ctx, err := s.withProviderHandler(ctx)
	if err != nil {
		return err
	}
	result, err := s.runProviderTool(ctx, sender, request, false)
	if err != nil {
		return err
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return stream.Send(&runtimev1.ProviderToolInvokeFrameV1{Frame: &runtimev1.ProviderToolInvokeFrameV1_Result{Result: result}})
}

// ProviderToolCall is one provider tool call of an HTTP caller: the desktop
// app's executeRemoteToolkitTool (#4015), which names the toolkit, the tool and
// the model's arguments, and has already been authorized for them.
type ProviderToolCall struct {
	ProjectID objectids.ProjectID
	ToolkitID objectids.ToolkitID
	Tool      string
	Arguments json.RawMessage
	RequestID string
}

// ErrProviderToolNotReadOnly refuses, on the desktop path, a provider tool the
// facade does not mark read-only: that path retries a call it got no answer
// for, which is safe for a read only.
var ErrProviderToolNotReadOnly = status.Error(codes.PermissionDenied, "the tool is not one the platform knows to only read")

// IsProviderToolkitType reports whether toolkitType is one the bridge routes.
func (s *Server) IsProviderToolkitType(toolkitType string) bool {
	return s != nil && s.facadeFor(toolkitType) != nil
}

// CallProviderTool runs one provider tool for an HTTP caller (#4015) exactly as
// InvokeProviderTool runs it for the worker: the same toolkit read, catalogue
// check and facade invocation, in process, as the caller whose bearer is
// given (the desktop's own token, never one the bridge holds). Only a tool the
// facade marks read-only runs here. The answer is the finished invocation; a
// refusal is a gRPC status naming why.
func (s *Server) CallProviderTool(ctx context.Context, bearer string, call ProviderToolCall) (*runtimev1.ProviderToolResultV1, error) {
	if bearer == "" {
		// The route admits token callers only, so a call with no bearer to
		// run as is a credential the edge read and this path cannot use:
		// refused with the authentication signal the edge's own malformed
		// authorization raises.
		accesssignal.Emit(ctx, accesssignal.Refusal{
			Kind: accesssignal.KindAuthnFailed, Reason: "authorization_header_malformed", Plane: "bearer_token",
		})
		return nil, status.Error(codes.Unauthenticated, "the call carries no bearer")
	}
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+bearer))
	request := &runtimev1.ProviderToolInvokeRequestV1{
		ProjectId: call.ProjectID.Int64(), ToolkitId: strconv.FormatInt(call.ToolkitID.Int64(), 10),
		ToolName: call.Tool, ToolParamsJson: call.Arguments, RequestId: call.RequestID,
	}
	return s.runProviderTool(ctx, newSender(func(string) error { return nil }), request, true)
}

// runProviderTool is one provider tool call: the checks, the invocation and its
// polling to a terminal state. readOnlyOnly refuses a tool the facade does not
// mark read-only.
func (s *Server) runProviderTool(ctx context.Context, sender *sender, request *runtimev1.ProviderToolInvokeRequestV1, readOnlyOnly bool) (*runtimev1.ProviderToolResultV1, error) {
	tool := request.GetToolName()
	if tool == "" || len(tool) > maxNameBytes || !printable(tool) || strings.ContainsAny(tool, "/\\?#%") {
		return nil, status.Error(codes.InvalidArgument, "tool_name is not a tool name")
	}
	if len(request.GetRequestId()) > maxNameBytes || !printable(request.GetRequestId()) {
		return nil, status.Error(codes.InvalidArgument, "request_id is not a label")
	}
	params := json.RawMessage(request.GetToolParamsJson())
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(params, &object); err != nil || object == nil {
		return nil, status.Error(codes.InvalidArgument, "tool_params_json is not a JSON object")
	}
	toolkit, facade, err := s.readProviderToolkit(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), request.GetToolkitId())
	if err != nil {
		return nil, err
	}
	if !toolkit.selected(tool) {
		return nil, status.Error(codes.PermissionDenied, "the tool is not selected on this toolkit")
	}
	if !facade.agentMay(toolkit.Type, tool) {
		return nil, status.Error(codes.PermissionDenied, "the tool is not one agents may run on this toolkit")
	}
	if governedCall(ctx) && !governedMay(toolkit.Type, tool) {
		return nil, status.Error(codes.PermissionDenied, GovernedRefusalCode+
			": a run governed by the enterprise credential profile may call only the provider's index reads, and this tool is not one")
	}
	if readOnlyOnly && !facade.readOnly(toolkit.Type, tool) {
		return nil, ErrProviderToolNotReadOnly
	}
	// The same catalogue the listing read: a tool the type policy or a
	// guardrail withholds from the caller is refused here too, whatever the
	// worker asks for.
	offered, err := s.catalogueTools(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), toolkit.Type)
	if err != nil {
		return nil, err
	}
	if !offered.offers(tool) {
		return nil, status.Error(codes.PermissionDenied, "the tool is not offered to the caller")
	}
	if err := s.checkReference(ctx, objectids.ProjectIDFromInt64(request.GetProjectId()), request.GetToolkitId(), toolkit); err != nil {
		return nil, err
	}
	toolkitID, _ := strconv.ParseInt(request.GetToolkitId(), 10, 64)
	body, err := json.Marshal(map[string]any{
		"configuration": map[string]any{"application_id": toolkitID, "parameters": toolkit.settings()},
		"parameters":    params,
	})
	if err != nil || len(body) > maxRequestBytes {
		return nil, status.Error(codes.InvalidArgument, "the provider call is too large")
	}
	route := providerRoute{
		facade: facade, project: strconv.FormatInt(request.GetProjectId(), 10),
		family: toolkit.Type, tool: tool, requestID: request.GetRequestId(),
	}
	invocation, err := s.startProviderInvocation(ctx, route, body)
	if err != nil {
		return nil, err
	}
	s.logger.InfoContext(ctx, "internaltoolgrpc: provider tool invoked",
		"request_id", request.GetRequestId(), "family", toolkit.Type, "tool", tool,
		"toolkit_id", request.GetToolkitId(), "invocation_id", invocation)
	if err := sender.admitted(); err != nil {
		s.cancelProviderInvocation(ctx, route, invocation)
		return nil, err
	}
	result, err := s.awaitProviderInvocation(ctx, sender, route, invocation)
	if err != nil {
		return nil, err
	}
	result.ToolkitId, result.ToolkitType, result.InvocationId = request.GetToolkitId(), toolkit.Type, invocation
	return result, nil
}

// providerRoute fills a facade's path patterns for one call.
type providerRoute struct {
	facade                *ProviderFacade
	project, family, tool string
	// requestID is the worker's label of the call, for the logs.
	requestID string
}

func (r providerRoute) fill(pattern, invocation string) string {
	return strings.NewReplacer(
		"{project_id}", r.project,
		"{toolkit_name}", url.PathEscape(r.family),
		"{tool_name}", url.PathEscape(r.tool),
		"{invocation_id}", url.PathEscape(invocation),
	).Replace(pattern)
}

// startProviderInvocation POSTs the invoke and answers the invocation id.
func (s *Server) startProviderInvocation(ctx context.Context, route providerRoute, body []byte) (string, error) {
	request, err := s.request(ctx, route.fill(route.facade.InvokePath, ""), body, "application/json")
	if err != nil {
		return "", err
	}
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serveProvider(ctx, writer, request); err != nil {
		return "", err
	}
	if !platformcall.Success(writer.Status()) {
		return "", refuse(ctx, writer.Status(), writer.Body())
	}
	var accepted struct {
		InvocationID string `json:"invocation_id"`
	}
	if err := json.Unmarshal(writer.Body(), &accepted); err != nil || accepted.InvocationID == "" || !printable(accepted.InvocationID) {
		return "", status.Error(codes.Internal, "the provider accepted the call but named no invocation")
	}
	return accepted.InvocationID, nil
}

// awaitProviderInvocation polls until the invocation ends. Every way this
// stops waiting short of an end (the caller gone, a failed poll, the call
// over providerMaxWait) cancels the invocation on the provider, so nothing
// runs on and spends after the bridge has stopped reading it.
func (s *Server) awaitProviderInvocation(ctx context.Context, sender *sender, route providerRoute, invocation string) (*runtimev1.ProviderToolResultV1, error) {
	started := time.Now()
	keepalive := started
	empty := 0
	for {
		path := route.fill(route.facade.InvocationPath, invocation)
		body, err := s.get(ctx, path, "invocation poll")
		if err != nil {
			s.cancelProviderInvocation(ctx, route, invocation)
			return nil, err
		}
		if result, done := providerTerminal(body); done {
			if result.GetOk() && result.GetResult() == "" && empty < providerEmptyGrace {
				empty++
			} else {
				return result, nil
			}
		}
		if time.Since(started) >= providerMaxWait {
			s.cancelProviderInvocation(ctx, route, invocation)
			return nil, status.Errorf(codes.DeadlineExceeded, "the provider did not answer within %s", providerMaxWait)
		}
		if time.Since(keepalive) >= keepaliveInterval {
			sender.running()
			keepalive = time.Now()
		}
		if sendErr := sender.err(); sendErr != nil {
			s.cancelProviderInvocation(ctx, route, invocation)
			return nil, sendErr
		}
		timer := time.NewTimer(providerPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.cancelProviderInvocation(ctx, route, invocation)
			return nil, platformcall.ContextStatus(ctx)
		case <-timer.C:
		}
	}
}

// cancelProviderInvocation DELETEs the invocation as the same caller, on a
// context the departed caller no longer cancels.
func (s *Server) cancelProviderInvocation(ctx context.Context, route providerRoute, invocation string) {
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerCancelTimeout)
	defer cancel()
	request, err := platformcall.NewRequest(cancelCtx, http.MethodDelete, route.fill(route.facade.InvocationPath, invocation), nil, nil)
	if err != nil {
		return
	}
	writer := platformcall.NewBuffer(maxRefusalBytes)
	if aborted := platformcall.Serve(s.providerHandler(ctx), writer, request, s.logger); aborted || !platformcall.Success(writer.Status()) {
		s.logger.WarnContext(cancelCtx, "internaltoolgrpc: the provider invocation could not be cancelled",
			"status", writer.Status(), "family", route.family, "tool", route.tool,
			"request_id", route.requestID, "invocation_id", invocation)
	}
}
