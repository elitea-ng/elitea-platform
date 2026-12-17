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
	"google.golang.org/grpc/status"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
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
}

// providerPollInterval is how often a running invocation is polled. A
// variable so tests can shorten it.
var providerPollInterval = time.Second

const (
	// maxProviderResultBytes bounds the answer one tool call returns.
	maxProviderResultBytes = 512 << 10
	// providerCancelTimeout bounds the cancel sent when the caller goes away.
	providerCancelTimeout = 10 * time.Second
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
	ID            json.Number    `json:"id"`
	Type          string         `json:"type"`
	Settings      map[string]any `json:"settings"`
	ToolkitConfig map[string]any `json:"toolkit_config"`
}

func (t providerToolkit) settings() map[string]any {
	if t.Settings != nil {
		return t.Settings
	}
	if t.ToolkitConfig != nil {
		return t.ToolkitConfig
	}
	return map[string]any{}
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
func (s *Server) readProviderToolkit(ctx context.Context, projectID int64, toolkitID string) (providerToolkit, *ProviderFacade, error) {
	if len(s.providers) == 0 {
		return providerToolkit{}, nil, status.Error(codes.FailedPrecondition, "no provider facade is served in this deployment")
	}
	if projectID <= 0 {
		return providerToolkit{}, nil, status.Error(codes.InvalidArgument, "project_id must be positive")
	}
	if !validToolkitID(toolkitID) {
		return providerToolkit{}, nil, status.Error(codes.InvalidArgument, "toolkit_id is not a toolkit id")
	}
	path := "/api/v2/elitea_core/tool/prompt_lib/" + strconv.FormatInt(projectID, 10) + "/" + toolkitID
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

// get serves one in-process GET and answers its body, or the refusal.
func (s *Server) get(ctx context.Context, path, what string) ([]byte, error) {
	request, err := platformcall.NewRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serve(ctx, writer, request); err != nil {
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
	if _, err := s.authorizeOBOMetadata(ctx, request.GetProjectId(), "read"); err != nil {
		return nil, err
	}
	toolkit, _, err := s.readProviderToolkit(ctx, request.GetProjectId(), request.GetToolkitId())
	if err != nil {
		return nil, err
	}
	body, err := s.get(ctx, "/api/v2/elitea_core/toolkits/prompt_lib/"+strconv.FormatInt(request.GetProjectId(), 10), "type catalogue")
	if err != nil {
		return nil, err
	}
	var catalogue map[string]struct {
		Properties struct {
			SelectedTools struct {
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
				ArgsSchemas map[string]json.RawMessage `json:"args_schemas"`
			} `json:"selected_tools"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &catalogue); err != nil {
		return nil, status.Error(codes.Internal, "the type catalogue is not JSON")
	}
	entry, found := catalogue[toolkit.Type]
	if !found {
		// The deployment's type policy hides the type from this caller.
		return nil, status.Error(codes.PermissionDenied, "the toolkit type is not available to the caller")
	}
	selection := entry.Properties.SelectedTools
	tools := make([]*runtimev1.ProviderToolV1, 0, len(selection.Items.Enum))
	for _, name := range selection.Items.Enum {
		schema, ok := selection.ArgsSchemas[name]
		if !ok || !toolkit.selected(name) {
			continue
		}
		var described struct {
			Description string `json:"description"`
		}
		_ = json.Unmarshal(schema, &described)
		tools = append(tools, &runtimev1.ProviderToolV1{Name: name, Description: described.Description, InputSchemaJson: schema})
	}
	return &runtimev1.ProviderToolListResponseV1{ToolkitType: toolkit.Type, Tools: tools}, nil
}

// InvokeProviderTool starts the invocation through the facade, then polls it.
func (s *Server) InvokeProviderTool(request *runtimev1.ProviderToolInvokeRequestV1, stream grpc.ServerStreamingServer[runtimev1.ProviderToolInvokeFrameV1]) error {
	ctx := stream.Context()
	if _, err := s.authorizeOBOMetadata(ctx, request.GetProjectId(), "run"); err != nil {
		return err
	}
	tool := request.GetToolName()
	if tool == "" || len(tool) > maxNameBytes || !printable(tool) || strings.ContainsAny(tool, "/\\?#%") {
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
	toolkit, facade, err := s.readProviderToolkit(ctx, request.GetProjectId(), request.GetToolkitId())
	if err != nil {
		return err
	}
	if !toolkit.selected(tool) {
		return status.Error(codes.PermissionDenied, "the tool is not selected on this toolkit")
	}
	toolkitID, _ := strconv.ParseInt(request.GetToolkitId(), 10, 64)
	body, err := json.Marshal(map[string]any{
		"configuration": map[string]any{"application_id": toolkitID, "parameters": toolkit.settings()},
		"parameters":    params,
	})
	if err != nil || len(body) > maxRequestBytes {
		return status.Error(codes.InvalidArgument, "the provider call is too large")
	}
	route := providerRoute{facade: facade, project: strconv.FormatInt(request.GetProjectId(), 10), family: toolkit.Type, tool: tool}
	invocation, err := s.startProviderInvocation(ctx, route, body)
	if err != nil {
		return err
	}
	sender := newSender(func(stage string) error {
		return stream.Send(&runtimev1.ProviderToolInvokeFrameV1{Frame: &runtimev1.ProviderToolInvokeFrameV1_Progress{Progress: &runtimev1.InternalToolProgressV1{Stage: stage}}})
	})
	if err := sender.admitted(); err != nil {
		s.cancelProviderInvocation(ctx, route, invocation)
		return err
	}
	result, err := s.awaitProviderInvocation(ctx, sender, route, invocation)
	if err != nil {
		return err
	}
	result.ToolkitId, result.ToolkitType, result.InvocationId = request.GetToolkitId(), toolkit.Type, invocation
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return stream.Send(&runtimev1.ProviderToolInvokeFrameV1{Frame: &runtimev1.ProviderToolInvokeFrameV1_Result{Result: result}})
}

// providerRoute fills a facade's path patterns for one call.
type providerRoute struct {
	facade                *ProviderFacade
	project, family, tool string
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
	if err := s.serve(ctx, writer, request); err != nil {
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

// awaitProviderInvocation polls until the invocation ends. A caller that
// goes away cancels it on the provider.
func (s *Server) awaitProviderInvocation(ctx context.Context, sender *sender, route providerRoute, invocation string) (*runtimev1.ProviderToolResultV1, error) {
	keepalive := time.Now()
	for {
		path := route.fill(route.facade.InvocationPath, invocation)
		body, err := s.get(ctx, path, "invocation poll")
		if err != nil {
			if ctx.Err() != nil {
				s.cancelProviderInvocation(ctx, route, invocation)
			}
			return nil, err
		}
		if result, done := providerTerminal(body); done {
			return result, nil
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
	if aborted := platformcall.Serve(s.handler, writer, request, s.logger); aborted || !platformcall.Success(writer.Status()) {
		s.logger.WarnContext(cancelCtx, "internaltoolgrpc: the provider invocation could not be cancelled",
			"status", writer.Status(), "family", route.family, "tool", route.tool)
	}
}
