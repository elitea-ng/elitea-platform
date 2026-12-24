package desktopops

// A provider toolkit's tool on the desktop's local agent (#4015): DeepWiki's
// `wikis_query` and `wiki_query`, Inventory's `inventory_search`.
//
// The cloud worker's single-tool run (toolkit.call_tool.v1) has no provider
// bridge, so such a call used to be refused there. It now runs in process
// through the same bridge a cloud turn's provider toolkit uses: the toolkit
// row and the type catalogue read as the caller, then the provider facade's
// invoke route (its permission, admission, reference expansion, egress check
// and callback grant), polled to its end. It runs as the desktop's own token,
// after every check executeRemoteToolkitTool makes (the live turn, the frozen
// version's selection, the guardrails, the rate limit). Only a tool the
// platform marks read-only runs here: this path retries a call it got no
// answer for, which is safe for a read only.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopwire"
)

// providerToolTimeout bounds one provider call on the desktop path; the
// bridge cancels the provider's invocation when it is reached.
const providerToolTimeout = 10 * time.Minute

// ProviderToolCall is one authorized call of a provider toolkit's tool.
type ProviderToolCall struct {
	ProjectID objectids.ProjectID
	ToolkitID objectids.ToolkitID
	Tool      string
	Arguments json.RawMessage
	RequestID string
	// Bearer is the caller's own token, as it authenticated this request.
	Bearer string
}

// ProviderToolAnswer is a finished provider invocation.
type ProviderToolAnswer struct {
	OK        bool
	Result    string
	Truncated bool
}

// ProviderToolRefusal is a refusal of the call, with the HTTP status the
// bridge's refusal maps to and its sentence.
type ProviderToolRefusal struct {
	HTTPStatus int
	Message    string
}

func (r *ProviderToolRefusal) Error() string { return r.Message }

// ProviderToolCaller runs provider tools (the composition root's adapter over
// internaltoolgrpc.Server.CallProviderTool).
type ProviderToolCaller interface {
	IsProviderToolkitType(toolkitType string) bool
	CallProviderTool(ctx context.Context, call ProviderToolCall) (ProviderToolAnswer, error)
}

// ProviderToolBridge is the late-bound ProviderToolCaller: the route is
// composed before the router it runs the facades on. Unbound, no type is a
// provider type and calls go to the cloud worker as before.
type ProviderToolBridge struct {
	caller atomic.Pointer[ProviderToolCaller]
}

func NewProviderToolBridge() *ProviderToolBridge { return &ProviderToolBridge{} }

// Bind sets the caller; a nil caller is ignored.
func (b *ProviderToolBridge) Bind(caller ProviderToolCaller) {
	if b != nil && caller != nil {
		b.caller.Store(&caller)
	}
}

func (b *ProviderToolBridge) bound() ProviderToolCaller {
	if b == nil {
		return nil
	}
	if caller := b.caller.Load(); caller != nil {
		return *caller
	}
	return nil
}

// IsProviderToolkitType reports whether the bound caller routes toolkitType.
func (b *ProviderToolBridge) IsProviderToolkitType(toolkitType string) bool {
	caller := b.bound()
	return caller != nil && caller.IsProviderToolkitType(toolkitType)
}

// CallProviderTool runs the call on the bound caller.
func (b *ProviderToolBridge) CallProviderTool(ctx context.Context, call ProviderToolCall) (ProviderToolAnswer, error) {
	caller := b.bound()
	if caller == nil {
		return ProviderToolAnswer{}, &ProviderToolRefusal{HTTPStatus: http.StatusNotImplemented, Message: "this deployment serves no provider bridge"}
	}
	return caller.CallProviderTool(ctx, call)
}

// requestBearer is the token the request authenticated with: the
// Authorization bearer, or the X-API-Key a legacy client sends.
func requestBearer(request *http.Request) string {
	if value, ok := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(request.Header.Get("X-API-Key"))
}

// runProviderTool runs one provider tool call and answers it in the shape a
// saved toolkit's call answers.
func (h *remoteToolkitHandler) runProviderTool(
	writer http.ResponseWriter,
	request *http.Request,
	call *remoteCall,
	requestID string,
	arguments json.RawMessage,
	charge func(),
) {
	charge()
	ctx, cancel := context.WithTimeout(request.Context(), providerToolTimeout)
	defer cancel()
	answer, err := h.provider.CallProviderTool(ctx, ProviderToolCall{
		ProjectID: objectids.ProjectIDFromInt64(call.project), ToolkitID: objectids.ToolkitIDFromInt64(call.toolkit), Tool: call.toolName,
		Arguments: arguments, RequestID: requestID, Bearer: requestBearer(request),
	})
	body := map[string]any{
		"ok": false, "toolkit_id": call.toolkit, "toolkit_type": call.toolkitType, "tool_name": call.toolName,
	}
	if err != nil {
		call.outcome = "run_error"
		var refusal *ProviderToolRefusal
		if !errors.As(err, &refusal) {
			refusal = &ProviderToolRefusal{HTTPStatus: http.StatusBadGateway, Message: "the provider bridge failed"}
		}
		switch refusal.HTTPStatus {
		case http.StatusForbidden, http.StatusNotFound:
			call.outcome = "refused"
			body["error"] = "remote_tool_unsupported"
			body["reason"] = "worker_refused"
			body["message"] = refusal.Message
			desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, body)
		case http.StatusBadRequest:
			// The call itself (its arguments, its size) is what the bridge
			// refused: the model can fix it and call again.
			call.outcome = "invalid"
			desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call", refusal.Message)
		case http.StatusUnprocessableEntity:
			// Not a toolkit the bridge serves to agents.
			call.outcome = "refused"
			body["error"] = "remote_tool_unsupported"
			body["reason"] = "unsupported_toolkit"
			body["message"] = refusal.Message
			desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, body)
		case http.StatusNotImplemented:
			desktopwire.WriteError(writer, http.StatusNotImplemented, "remote_toolkit_unavailable", refusal.Message)
		case http.StatusServiceUnavailable, http.StatusTooManyRequests:
			writer.Header().Set("Retry-After", "1")
			desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now", refusal.Message)
		default:
			body["error"] = "remote_toolkit_failed"
			body["message"] = refusal.Message
			desktopwire.WriteJSON(writer, http.StatusBadGateway, body)
		}
		return
	}
	if !answer.OK {
		// The provider ran and failed: the answer the agent loop needs.
		call.outcome = "tool_error"
		body["status"] = "tool_error"
		body["error"] = answer.Result
		desktopwire.WriteJSON(writer, http.StatusOK, body)
		return
	}
	call.outcome = "ok"
	body["ok"] = true
	body["status"] = "ok"
	// The shape a cloud turn's provider tool answers the model with, so a
	// wiki answer's citations read the same on the desktop.
	body["result"] = map[string]any{
		"output": answer.Result, "toolkit_id": call.toolkit, "toolkit_type": call.toolkitType,
		"truncated": answer.Truncated,
	}
	desktopwire.WriteJSON(writer, http.StatusOK, body)
}
