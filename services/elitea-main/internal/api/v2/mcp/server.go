package mcp

// The MCP streamable-HTTP transport and protocol dispatch — issue 252 P2/P3.
//
//	GET|POST /app/{projectID}/mcp[/{category}|/{entity}/{entityVersionID}]
//
// Authentication and tenant scope are the router's (`apimw.Auth` plus
// `apimw.RequireProjectAccess`), which is why nothing in this file re-derives
// them: by the time a handler here runs, the caller is an authenticated
// principal with a role in {projectID}. The legacy runtime performs the same
// two checks inline (`auth.current_user()` then `list_user_projects`).

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// supportedProtocolVersions are the MCP revisions this server will name in an
// initialize result, newest first.
//
// The legacy runtime pins "2024-11-05" unconditionally. Echoing the client's
// version when it is one we speak is what the specification asks for, and it
// matters in practice: a client that requested 2025-06-18 and is answered
// 2024-11-05 is told, correctly, that the server is older than it is, and
// several clients then downgrade behaviour they did not need to. Everything
// this server implements — initialize, tools/list, tools/call — is identical
// across all three revisions.
var supportedProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// sseUnavailableMessage is the legacy runtime's exact wording for a GET on this path.
const sseUnavailableMessage = "The server does not offer an SSE stream at this endpoint"

// Endpoint serves every MCP protocol request, in all three scopes.
func (h *Handler) Endpoint(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled(r.Context()) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": mcpDisabledMessage})
		return
	}
	schema, ok := projectSchema(chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project id"})
		return
	}

	// A GET on a streamable-HTTP endpoint is the client asking to open the
	// server→client notification stream. This server never initiates a
	// message: it has no subscriptions, no progress notifications and no
	// listChanged events (see the capabilities below), so there is nothing to
	// stream and 405 is the specification's answer for exactly that case. The
	// legacy runtime refuses the same way, with this same sentence.
	if r.Method == http.MethodGet {
		if h.resumeCodec != nil && r.Header.Get("Last-Event-ID") != "" {
			h.resumeToolStream(w, r, schema)
			return
		}
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": sseUnavailableMessage})
		return
	}

	requestScope, err := parseScope(chi.URLParam(r, "*"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	body, err := mcpwire.ReadBody(r)
	if errors.Is(err, mcpwire.ErrBodyTooLarge) {
		writeRPC(w, http.StatusOK, newError(nil, codeInvalidRequest, "request body too large"))
		return
	}
	if err != nil {
		writeRPC(w, http.StatusOK, newError(nil, codeParseError, "could not read request body"))
		return
	}

	message, err := mcpwire.DecodeMessage(body)
	if err != nil {
		code, text := codeParseError, "invalid JSON"
		if errors.Is(err, mcpwire.ErrBatchUnsupported) {
			code, text = codeInvalidRequest,
				"JSON-RPC batches are not supported; send one message per request"
		}
		writeRPC(w, http.StatusOK, newError(nil, code, text))
		return
	}

	// A notification carries no id, so there is no response to correlate. The
	// specification requires 202 with an empty body; the legacy runtime answers
	// 200 with `{}`, which clients tolerate but which is indistinguishable from a
	// successful request-response and confuses any client that checks. This is
	// the one place this port deliberately does not copy the legacy status code.
	//
	// The message is not otherwise acted on: the only notification a client
	// sends this server is `notifications/initialized`, which is an
	// acknowledgement, and a stateless server has no handshake state to
	// advance with it.
	if message.IsNotification() {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if message.JSONRPC != "2.0" || message.Method == "" {
		writeRPC(w, http.StatusOK, newError(message.ID, codeInvalidRequest, "not a JSON-RPC 2.0 request"))
		return
	}

	if message.Method == "tools/call" && !h.credentialMayCall(w, r, schema, requestScope, message) {
		return
	}
	if message.Method == "tools/call" && h.resumeCodec != nil && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		h.streamToolCall(w, r, schema, requestScope, message)
		return
	}
	writeRPC(w, http.StatusOK, h.dispatch(r, schema, requestScope, message))
}

// dispatch routes one JSON-RPC request to its method handler.
func (h *Handler) dispatch(r *http.Request, schema string, s scope, message rpcMessage) rpcResponse {
	switch message.Method {
	case "initialize":
		return newResult(message.ID, initializeResult(s, message.Params))
	case "ping":
		// An empty result object is the whole of the ping contract.
		return newResult(message.ID, map[string]any{})
	case "tools/list":
		return h.listTools(r, schema, s, message)
	case "tools/call":
		return h.callTool(r, schema, s, message)
	default:
		return newError(message.ID, codeMethodNotFound,
			"'"+message.Method+"' is not supported by this server")
	}
}

// initializeResult answers the handshake.
//
// The capabilities are the ones this server actually has, which is a shorter
// list than the legacy one. The legacy runtime declares `logging`, `resources`,
// `prompts` and `tools.listChanged: true`; it implements none of them —
// `logging/setLevel` returns an empty result and nothing is ever logged to the
// client, there is no resource or prompt handler at all, and no listChanged
// notification is ever sent (it could not be: the HTTP path has no open stream
// to send it on). Declaring a capability is a promise a client acts on — it
// will send `resources/list`, or wait for a `listChanged` that never arrives —
// so only `tools` is declared here, with `listChanged: false`.
func initializeResult(s scope, params json.RawMessage) map[string]any {
	name, instructions := s.serverIdentity()
	return map[string]any{
		"protocolVersion": negotiateProtocolVersion(params),
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    name,
			"version": "0.1.0",
		},
		"instructions": instructions,
	}
}

// negotiateProtocolVersion echoes the client's requested revision when this
// server speaks it, and otherwise names the newest revision it does speak —
// which is what the specification tells the client to check and, if it cannot
// live with, disconnect over.
func negotiateProtocolVersion(params json.RawMessage) string {
	var parsed struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &parsed) // a malformed params object just means "no preference"
	}
	for _, version := range supportedProtocolVersions {
		if parsed.ProtocolVersion == version {
			return version
		}
	}
	return supportedProtocolVersions[0]
}

func (h *Handler) listTools(r *http.Request, schema string, s scope, message rpcMessage) rpcResponse {
	tools, err := h.source.tools(r.Context(), schema, s)
	if err != nil {
		// The cause is logged by the recovery/telemetry middleware; the wire
		// gets a typed message and never `err.Error()`.
		return newError(message.ID, codeInternalError, "tool listing is temporarily unavailable")
	}
	tools = visibleToCredential(r, tools)
	for index := range tools {
		tools[index] = withEndpointProjectSchema(tools[index])
	}
	sortToolsByName(tools)
	if tools == nil {
		tools = []Tool{}
	}
	// `nextCursor` is omitted rather than sent as null: the field is optional
	// and a null value makes some clients paginate into a second request.
	return newResult(message.ID, map[string]any{"tools": tools})
}

// ToolExecutionUnavailableReason is what a `tools/call` gets back on a
// deployment with NO EXECUTION RUNTIME — `runtime.enabled` off, so the
// composition root has neither execution use case to hand this package.
//
// Exported so the acceptance tests pin the stated reason, not just the shape.
//
// On a runtime-less deployment both execution paths the legacy runtime has are
// out of reach:
//
//   - an AGENT tool runs `do_predict`, the legacy prediction entry point. The
//     transport that reached it from Go was removed in issue 126 and its
//     replacement — the runtime command bus and a worker — is not
//     running at all on such a deployment.
//   - a TOOLKIT tool runs `do_runtool`, which dispatches into the SDK toolkit
//     the worker holds. The native replacement uses the same durable transport
//     with a separately gated direct-read capability.
//
// With the runtime enabled, either seam may be composed independently. A
// missing toolkit seam gets ToolkitExecutionUnavailableReason; a missing agent
// seam gets this result.
//
// It is returned as a CallToolResult with `isError: true` rather than a
// JSON-RPC error because that is what the specification reserves for a tool
// that ran and failed, and it is what puts the sentence in front of the model
// driving the client instead of only in the client's console.
const ToolExecutionUnavailableReason = "this MCP server can list this project's tools but cannot run them on this " +
	"deployment because neither the durable agent runtime nor the durable direct-tool runtime is enabled. " +
	"Nothing was executed and nothing was changed."

func (h *Handler) callTool(r *http.Request, schema string, s scope, message rpcMessage) rpcResponse {
	return h.callToolWithObservers(r, schema, s, message, nil, nil)
}

func (h *Handler) callToolWithObservers(r *http.Request, schema string, s scope, message rpcMessage, observer agentResultObserver, toolkitObserver toolkitResultObserver) rpcResponse {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	decoder := json.NewDecoder(bytes.NewReader(message.Params))
	decoder.UseNumber()
	if err := decoder.Decode(&params); err != nil || strings.TrimSpace(params.Name) == "" {
		return newError(message.ID, codeInvalidParams, "tools/call requires a 'name' parameter")
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	// Preserve the original JSON bytes for the Python toolkit command.
	var rawParams struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(message.Params, &rawParams)

	// The name is resolved against the SAME listing tools/list serves, in the
	// same scope. Without that, a call scoped to one toolkit could name a tool
	// belonging to another, and the eventual executor would have been handed a
	// tool the caller was never shown.
	tools, err := h.source.tools(r.Context(), schema, s)
	if err != nil {
		return newError(message.ID, codeInternalError, "tool lookup is temporarily unavailable")
	}
	var target Tool
	found := false
	for _, tool := range tools {
		if tool.Name == params.Name {
			target = tool
			found = true
			break
		}
	}
	if !found {
		// Unknown name is a caller error, so it is a protocol error rather than
		// an isError result — the distinction the specification draws is
		// "the request was wrong" versus "the tool ran and failed".
		return newError(message.ID, codeInvalidParams, "unknown tool: "+params.Name)
	}

	if missingScope(r, target) != "" {
		// Unreachable through Endpoint, which refuses with 403 before this; it
		// holds for every other way in.
		return newError(message.ID, codeInvalidParams, "unknown tool: "+params.Name)
	}
	projectID, ok := runProjectID(r)
	if !ok {
		// Unreachable in practice: Endpoint already refused a project id that
		// is not a plain positive integer before this handler was reached.
		return newError(message.ID, codeInvalidParams, "invalid project id")
	}
	// A verified remote agent may call only tools in its asserted scope;
	// platform-internal tools have no toolkit type and are never in it.
	if !target.runnableAgent() && !target.runnableToolkitTool() {
		if refused := h.toolScopeRefusal(r.Context(), projectID, target); refused != nil {
			return newResult(message.ID, refused)
		}
	}
	if claims, ok := InternalOBOClaimsFromContext(r.Context()); ok {
		if refusal := AuthorizeOBOOperation(claims, projectID, s.category, target); refusal != nil {
			return newResult(message.ID, oboRefusalResult(refusal))
		}
	}
	if result, internal := h.callInternalTarget(r, projectID, target, params.Arguments); internal {
		return newResult(message.ID, result)
	}

	if h.start == nil && h.toolkitExecute == nil && h.toolRuns == nil {
		return newResult(message.ID, errorResult(ToolExecutionUnavailableReason))
	}
	if target.runnableToolkitTool() {
		if h.toolkitExecute == nil && h.toolRuns == nil {
			return newResult(message.ID, errorResult(ToolkitExecutionUnavailableReason))
		}
		actorUserID, refusal := h.authorizePermission(r, projectID, runPermission, "running a toolkit operation")
		if refusal != nil {
			return newResult(message.ID, refusal)
		}
		// A read-only refusal must never fall through to an effectful worker.
		if h.toolkitExecute != nil {
			return newResult(message.ID, h.runReadToolkitToolWithObserver(
				r.Context(), projectID, actorUserID, target, params.Arguments, toolkitObserver,
			))
		}
		return newResult(message.ID, h.runToolkitTool(
			r.Context(), projectID, actorUserID, target, rawParams.Arguments,
		))
	}
	if !target.runnableAgent() {
		return newResult(message.ID, errorResult(ToolkitExecutionUnavailableReason))
	}
	if h.start == nil {
		return newResult(message.ID, errorResult(ToolExecutionUnavailableReason))
	}

	task, _ := params.Arguments["task"].(string)
	task = strings.TrimSpace(task)
	if task == "" {
		// `task` is `required` in the schema this very server published, so an
		// empty one is the request being wrong rather than the tool failing.
		return newError(message.ID, codeInvalidParams,
			"tools/call on an agent requires a non-empty 'task' argument")
	}

	actorUserID, refusal := h.authorizeRun(r, projectID)
	if refusal != nil {
		return newResult(message.ID, refusal)
	}

	return newResult(message.ID, h.runAgentToolWithObserver(r.Context(), schema, projectID, actorUserID, target, task, observer))
}

// callInternalTarget runs target when it is an operation of one of the fixed
// internal builder categories, and reports whether it was one. It is the one
// dispatch both the MCP endpoint and CallPlatformTool (the desktop's
// executeRemoteToolkitTool, in process) go through, so the two cannot disagree
// about which executor, permission or project clamp an operation gets.
func (h *Handler) callInternalTarget(r *http.Request, projectID objectids.ProjectID, target Tool, arguments map[string]any) (map[string]any, bool) {
	if claims, ok := InternalOBOClaimsFromContext(r.Context()); ok {
		if refusal := AuthorizeOBOOperation(claims, projectID, "", target); refusal != nil {
			return oboRefusalResult(refusal), true
		}
	}
	switch {
	case target.internalDiscoveryOperation != "":
		return h.callInternalDiscoveryTool(r, projectID, target, arguments), true
	case target.internalDraftOperation != "":
		return h.callInternalDraftTool(r, projectID, target, arguments), true
	case target.internalApplicationOperation != "":
		return h.callInternalApplicationTool(r, projectID, target, arguments), true
	case target.internalSkillOperation != "":
		return h.callInternalSkillTool(r, projectID, target, arguments), true
	case target.internalToolkitOperation != "":
		return h.callInternalToolkitTool(r, projectID, target, arguments), true
	case target.internalConfigurationOperation != "":
		return h.callInternalConfigurationTool(r, projectID, target, arguments), true
	case target.internalChatOperation != "":
		return h.callInternalChatTool(r, projectID, target, arguments), true
	case target.internalNotificationOperation != "":
		return h.callInternalNotificationTool(r, projectID, target, arguments), true
	case target.internalProjectContextOperation != "":
		return h.callInternalProjectContextTool(r, projectID, target, arguments), true
	case target.internalSecretOperation != "":
		return h.callInternalSecretTool(r, projectID, target, arguments), true
	case target.internalBuilderOperation != "":
		return h.callInternalBuilderTool(r, projectID, target, arguments), true
	default:
		return nil, false
	}
}

func (h *Handler) callInternalApplicationTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalApplications == nil {
		return errorResult("this deployment cannot execute internal application tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "application", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		// Linking a toolkit is its own permission on the REST route; a version
		// update that links at least one must hold it too. Checked after the
		// tool's own permission, so a caller who holds neither is told about
		// that one.
		if tools, _ := arguments["tools"].([]any); target.internalApplicationOperation == internalUpdateVersion && len(tools) > 0 {
			allowed, err := h.hasPermissionsForActor(r.Context(), projectID, actorID, toolLinkPermission)
			if err != nil {
				return internalApplicationExecution{}, err
			}
			if !allowed {
				return jsonExecution(http.StatusForbidden, map[string]any{
					"error": "linking toolkits in this project requires the '" + toolLinkPermission +
						"' permission, which this caller does not hold. Nothing was executed.",
				})
			}
		}
		return h.internalApplications.Execute(
			r.Context(), projectID, actorID, target.internalApplicationOperation, arguments,
		)
	})
}

func (h *Handler) callInternalSkillTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalSkills == nil {
		return errorResult("this deployment cannot execute internal skill tools; nothing was executed")
	}
	if target.internalSkillOperation == internalDeleteSkillFile {
		if user, ok := auth.UserFromContext(r.Context()); ok && user.CredentialKind == auth.CredentialKindRun {
			return errorResult("internal run tokens cannot call delete_elitea_core_skill_file directly; use builder_propose with delete_files and user confirmation")
		}
		if _, isOBO := InternalOBOClaimsFromContext(r.Context()); isOBO {
			return errorResult("internal OBO tokens cannot call delete_elitea_core_skill_file directly; use builder_propose with delete_files and user confirmation")
		}
	}
	return h.callInternalTool(r, projectID, target, arguments, "skill", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalSkills.Execute(
			r.Context(), projectID, actorID, target.internalSkillOperation, arguments,
		)
	})
}

func (h *Handler) callInternalToolkitTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalToolkits == nil {
		return errorResult("this deployment cannot execute internal toolkit tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "toolkit", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalToolkits.Execute(
			r.Context(), projectID, actorID, target.internalToolkitOperation, arguments,
		)
	})
}

func (h *Handler) callInternalConfigurationTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalConfigurations == nil {
		return errorResult("this deployment cannot execute internal configuration tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "configuration", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalConfigurations.Execute(
			r.Context(), projectID, actorID, target.internalConfigurationOperation, arguments,
		)
	})
}

func (h *Handler) callInternalNotificationTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalNotifications == nil {
		return errorResult("this deployment cannot execute internal notification tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "notification", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalNotifications.Execute(
			r.Context(), projectID, actorID, target.internalNotificationOperation, arguments,
		)
	})
}

func (h *Handler) callInternalProjectContextTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalProjectContext == nil {
		return errorResult("this deployment cannot execute internal project context tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "project context", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalProjectContext.Execute(
			r.Context(), projectID, actorID, target.internalProjectContextOperation, arguments,
		)
	})
}

func (h *Handler) callInternalSecretTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
) map[string]any {
	if h.internalSecrets == nil {
		return errorResult("this deployment cannot execute internal secret tools; nothing was executed")
	}
	return h.callInternalTool(r, projectID, target, arguments, "secret", func(actorID objectids.UserID) (internalApplicationExecution, error) {
		return h.internalSecrets.Execute(
			r.Context(), projectID, actorID, target.internalSecretOperation, arguments,
		)
	})
}

// bindProjectArgument checks the project_id a client supplied and puts the
// path's project in its place. It answers the refusal text, or "" when the
// arguments are good.
//
// The path is the authority. Injection also lets an MCP client omit the
// otherwise repetitive project field without creating a second defaulting
// rule in each operation. A project is a GUID: a number is refused like any
// other text that names no project.
func bindProjectArgument(arguments map[string]any, projectID objectids.ProjectID) string {
	if supplied, present := arguments["project_id"]; present {
		parsed, ok := objectids.Param[objectids.ProjectID](scalarArgument(supplied))
		if !ok {
			return "project_id must be a project id (a GUID); nothing was executed"
		}
		if parsed != projectID {
			return "project_id must match the project in this MCP endpoint; nothing was executed"
		}
	}
	arguments["project_id"] = projectID.String()
	return ""
}

func (h *Handler) callInternalTool(
	r *http.Request,
	projectID objectids.ProjectID,
	target Tool,
	arguments map[string]any,
	category string,
	execute func(objectids.UserID) (internalApplicationExecution, error),
) map[string]any {
	if arguments == nil {
		arguments = make(map[string]any)
	}
	if refusal := bindProjectArgument(arguments, projectID); refusal != "" {
		return errorResult(refusal)
	}

	if target.permission == "" {
		return errorResult("this internal MCP tool has no permission contract, so nothing was executed")
	}
	actorID, refusal := h.authorizePermission(
		r, projectID, target.permission, "using internal MCP tool '"+target.Name+"'",
	)
	if refusal != nil {
		return refusal
	}
	execution, err := execute(actorID)
	if err != nil {
		return errorResult("the internal " + category + " operation failed; nothing else was disclosed")
	}
	text := strings.TrimSpace(string(execution.body))
	if execution.status == http.StatusNoContent && text == "" {
		text = "{}"
	}
	if execution.status >= http.StatusInternalServerError || !json.Valid([]byte(text)) {
		return errorResult("the internal " + category + " operation failed; nothing else was disclosed")
	}
	if execution.status < http.StatusOK || execution.status >= http.StatusMultipleChoices {
		return errorResult(text)
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
}

// authorizeRun decides whether this caller may EXECUTE in this project, and
// resolves the user the turn is attributed to.
//
// It returns either an actor id or a CallToolResult to send instead. The
// refusal is a result rather than a JSON-RPC error on purpose: the request was
// well formed and the model driving the client is the one that has to read why
// nothing ran.
//
// The permission is `models.chat.messages.create` in the DEFAULT mode — the
// same string and the same mode the chat start route requires
// (agentexecution.CurrentApplicationStartPermission /
// CurrentApplicationStartMode), restated here rather than imported because
// importing the route package from this one would point the dependency the
// wrong way. If those constants ever change, TestMCPRunUsesTheChatStartPermission
// fails.
func (h *Handler) authorizeRun(r *http.Request, projectID objectids.ProjectID) (objectids.UserID, map[string]any) {
	return h.authorizePermission(r, projectID, runPermission, "running an agent")
}

func (h *Handler) authorizePermission(
	r *http.Request,
	projectID objectids.ProjectID,
	permission string,
	action string,
) (objectids.UserID, map[string]any) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return objectids.UserID{}, errorResult(action + " requires an authenticated caller; nothing was executed")
	}
	if h.permissions == nil {
		// FAIL CLOSED. A handler with no resolver cannot decide, and "cannot
		// decide" must not mean "allowed" for the one capability on this
		// endpoint that spends money and drives tools.
		return objectids.UserID{}, errorResult("this deployment cannot authorize " + action + ", so nothing was executed")
	}
	resolution, err := h.permissions.ResolvePermissions(
		r.Context(), user, runPermissionMode, projectID.String(),
	)
	if err != nil {
		return objectids.UserID{}, errorResult("your permissions for this project could not be resolved, so nothing was executed")
	}
	allowed := false
	for _, heldPermission := range resolution.Permissions {
		if heldPermission == permission {
			allowed = true
			break
		}
	}
	if !allowed {
		return objectids.UserID{}, errorResult(action + " in this project requires the '" + permission +
			"' permission, which this caller does not hold. Nothing was executed.")
	}
	if !resolution.UserID.Valid() {
		// The resolver's contract is to populate this on success. A zero here
		// is a resolver bug, and admitting a turn authored by user 0 would
		// write chat rows nobody can be held to.
		return objectids.UserID{}, errorResult("your user identity could not be resolved, so nothing was executed")
	}
	return resolution.UserID, nil
}

const (
	// runPermission and runPermissionMode are agentexecution's
	// CurrentApplicationStartPermission and CurrentApplicationStartMode. See
	// authorizeRun for why they are restated rather than imported.
	runPermission     = "models.chat.messages.create"
	runPermissionMode = auth.PermissionModeDefault
)

// runProjectID re-reads the project id from the URL as a GUID.
//
// The handler chain carries the tenant SCHEMA, which is a quoted identifier and
// cannot be turned back into an id; the admission contract needs the id.
// Both come from the same URL parameter through the same validation, so they
// cannot name different projects.
func runProjectID(r *http.Request) (objectids.ProjectID, bool) {
	return objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
}

func writeRPC(w http.ResponseWriter, status int, response rpcResponse) {
	mcpwire.Write(w, status, response)
}

// credentialMayCall refuses, with 403 and the scope named in WWW-Authenticate,
// a tools/call that names a tool the credential's scopes do not cover. It
// answers false when it wrote the refusal. A name that is no tool, and a body
// that is no call, are left to dispatch. Every credential but an `mcp` session
// passes without a lookup.
func (h *Handler) credentialMayCall(w http.ResponseWriter, r *http.Request, schema string, s scope, message rpcMessage) bool {
	if _, scoped := scopedCredential(r); !scoped {
		return true
	}
	var params struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(message.Params, &params) != nil || params.Name == "" {
		return true
	}
	tools, err := h.source.tools(r.Context(), schema, s)
	if err != nil {
		return true
	}
	for _, tool := range tools {
		if tool.Name == params.Name {
			return !refuseScope(w, r, tool)
		}
	}
	return true
}
