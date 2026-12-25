// Package toolkitrun is the ONE HTTP mapping of a synchronous tool run.
//
// Two handlers own the same product action in different deployments — see the
// route decision in internal/application/toolkitcalltool/doc.go — and both must
// answer identically. A second copy of this mapping is how the two would come
// to disagree about what a tool error looks like, so there is one copy and both
// import it.
//
// # THE RESPONSE, AND WHERE IT DIFFERS FROM THE LEGACY RUNTIME
//
// The legacy `test_toolkit_tool` answers `serialize(result)` at 200 for every
// settled run, `{"error": "Timeout"}` at 400 on expiry, and `{"error": ...}` at
// 500 for anything else. It cannot tell the four conditions apart, because the
// SDK hands it one dict.
//
// This mapping keeps the 200 for a run that reached the tool — including a tool
// that RAISED, which is a completed run and the answer the caller asked for —
// and separates the two refusals that happen before any provider work:
//
//	OK                  200  ok:true  with the result
//	TOOL_ERROR          200  ok:false with the tool's own sentence
//	UNSUPPORTED_TOOLKIT 422  ok:false naming the type this image cannot build
//	UNKNOWN_TOOL        422  ok:false naming the tool
//	EFFECT_REFUSED      422  ok:false, reason effectful_tool_unavailable
//	POLICY_REFUSED      422  ok:false, reason tool_refused
//	runtime failure     500  ok:false with the runtime's safe message
//	bounded wait passed 504  ok:false with the task id, so the caller can poll
//
// 504 rather than the legacy 400: the run is STILL GOING and durable. 400 would
// tell the caller their request was wrong, and it was not.
package toolkitrun

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	toolkitdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// UseCase is the seam both handlers hold. A nil one means this deployment
// composes no runtime, and the handler answers the refusal it always did.
type UseCase interface {
	RunTool(context.Context, toolkitcalltoolapp.RunRequest) (toolkitcalltoolapp.RunOutcome, error)
}

// MaxRequestBodyBytes bounds one tool-run body. Arguments are caller content of
// unbounded size, and the entry bound that ultimately refuses them is inside
// the bundle factory — too late for the caller to see why.
const MaxRequestBodyBytes = int64(1 << 20)

// Body is the request shape both handlers decode. It is the legacy
// `TestToolkitToolInputModel` minus the fields this platform refuses to take
// from a caller.
//
// The legacy runtime accepts `toolkit_config.settings` from the request and
// runs the tool against them, which is how its UI tests unsaved form values.
// THIS SERVICE TAKES ONLY THE ID. The settings come from the saved row,
// resolved by the project-scoped resolver, because a caller that can supply
// settings can supply credentials — and the same choice was already made for
// index_data by StartUseCase ("The HTTP boundary never forwards client-supplied
// toolkit settings or credentials", indexing/start_handler.go). A tool run is
// not the place to reverse it.
//
// The cost, stated: testing UNSAVED settings is not possible through this
// route. A caller must save the toolkit first.
type Body struct {
	RequestID                 string          `json:"request_id"`
	LLMSettings               json.RawMessage `json:"llm_settings"`
	ToolkitConfig             json.RawMessage `json:"toolkit_config"`
	ToolName                  string          `json:"tool_name"`
	ToolParams                json.RawMessage `json:"tool_params"`
	LLMModel                  string          `json:"llm_model"`
	MCPAuthorizationReference string          `json:"mcp_authorization_reference"`
	LLMConfiguration          json.RawMessage `json:"llm_configuration"`
	MCPTokens                 json.RawMessage `json:"mcp_tokens"`
}

var errInvalidBody = errors.New("invalid tool-run request body")

// DecodeRequest turns one HTTP request into a RunRequest. toolkitID is the
// route's own {toolID} where the route carries one and 0 where it does not; a
// route that names the toolkit wins over the body, because the route is what
// the permission gate resolved.
func DecodeRequest(
	r *http.Request,
	projectID objectids.ProjectID, actorUserID objectids.UserID, routeToolkitID objectids.ToolkitID,
) (toolkitcalltoolapp.RunRequest, error) {
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	var body Body
	if err := decoder.Decode(&body); err != nil {
		return toolkitcalltoolapp.RunRequest{}, errInvalidBody
	}
	// Inline configuration and tokens need a claim-native reference contract.
	if len(body.LLMConfiguration) > 0 || len(body.MCPTokens) > 0 {
		return toolkitcalltoolapp.RunRequest{}, errInvalidBody
	}
	toolkitID := routeToolkitID
	if !toolkitID.Valid() {
		var err error
		if toolkitID, err = toolkitReferenceID(body.ToolkitConfig); err != nil {
			return toolkitcalltoolapp.RunRequest{}, errInvalidBody
		}
	}
	arguments := body.ToolParams
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	request := toolkitcalltoolapp.RunRequest{
		RequestID:                 body.RequestID,
		IdempotencyKey:            r.Header.Get("Idempotency-Key"),
		ProjectID:                 projectID,
		ActorUserID:               actorUserID,
		ToolkitID:                 toolkitID,
		ToolName:                  strings.TrimSpace(body.ToolName),
		Arguments:                 arguments,
		LLMModel:                  body.LLMModel,
		LLMSettings:               body.LLMSettings,
		MCPAuthorizationReference: body.MCPAuthorizationReference,
	}
	if err := request.Validate(); err != nil {
		return toolkitcalltoolapp.RunRequest{}, errInvalidBody
	}
	return request, nil
}

// WriteInvalidRequest is the answer for a body this boundary could not read.
func WriteInvalidRequest(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"ok": false, "error": "invalid request body",
	})
}

func toolkitReferenceID(raw json.RawMessage) (objectids.ToolkitID, error) {
	if len(raw) == 0 {
		return objectids.ToolkitID{}, errInvalidBody
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return objectids.ToolkitID{}, errInvalidBody
	}
	value := fields["toolkit_id"]
	if len(value) == 0 {
		// Some internal callers already use the post-resolution field name;
		// indexing/start_handler.go accepts the same pair.
		value = fields["id"]
	}
	if len(value) == 0 {
		return objectids.ToolkitID{}, errInvalidBody
	}
	text := strings.TrimSpace(string(value))
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		if err := json.Unmarshal(value, &text); err != nil {
			return objectids.ToolkitID{}, errInvalidBody
		}
	}
	id, err := objectids.ParseToolkitID(text)
	if err != nil || !id.Valid() {
		return objectids.ToolkitID{}, errInvalidBody
	}
	return id, nil
}

// WriteOutcome maps one settled run onto the HTTP answer.
func WriteOutcome(w http.ResponseWriter, outcome toolkitcalltoolapp.RunOutcome) {
	body := map[string]any{
		"ok":        outcome.Status == toolkitcalltoolapp.RunStatusOK,
		"task_id":   outcome.ExecutionID,
		"tool_name": outcome.ToolName,
	}
	if outcome.ToolkitType != "" {
		body["toolkit_type"] = outcome.ToolkitType
	}
	switch outcome.Status {
	case toolkitcalltoolapp.RunStatusOK:
		if outcome.Truncated {
			// No body at all, deliberately. The worker dropped an oversized
			// encoding rather than cutting it, because half a JSON document
			// reads as a corrupt result; passing on a `result` key here would
			// undo that by making the absence look like an empty answer.
			body["truncated"] = true
		} else if raw := json.RawMessage(outcome.ResultJSON); json.Valid(raw) && len(raw) > 0 {
			body["result"] = raw
		} else {
			// The worker guarantees canonical JSON, so this is a shape the
			// worker did not promise. It is relayed as a string rather than
			// dropped: the caller asked what the tool returned.
			body["result"] = outcome.ResultJSON
		}
		writeJSON(w, http.StatusOK, body)
	case toolkitcalltoolapp.RunStatusToolError:
		// 200, not 4xx or 5xx. The run REACHED the tool and the tool answered;
		// "it raised, and here is why" is the answer to "does this tool work
		// against my saved settings".
		body["error"] = outcome.ErrorMessage
		writeJSON(w, http.StatusOK, body)
	case toolkitcalltoolapp.RunStatusAuthorizationRequired:
		body["reason"] = "authorization_required"
		body["error"] = outcome.ErrorMessage
		body["authorization_required"] = outcome.AuthorizationRequired
		if outcome.AuthorizationRetry != nil {
			body["authorization_retry"] = outcome.AuthorizationRetry
		}
		writeJSON(w, http.StatusConflict, body)
	case toolkitcalltoolapp.RunStatusUnsupportedToolkit:
		body["reason"] = "unsupported_toolkit"
		body["error"] = outcome.ErrorMessage
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case toolkitcalltoolapp.RunStatusUnknownTool:
		body["reason"] = "unknown_tool"
		body["error"] = outcome.ErrorMessage
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case toolkitcalltoolapp.RunStatusEffectRefused:
		body["reason"] = ReasonEffectfulToolUnavailable
		body["error"] = toolSubject(outcome.ToolName) + " changes data, and this route only runs read-only tools."
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case toolkitcalltoolapp.RunStatusPolicyRefused:
		body["reason"] = ReasonToolRefused
		body["error"] = toolSubject(outcome.ToolName) + " is blocked by this deployment's tool policy, so it cannot be run here."
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case toolkitcalltoolapp.RunStatusSensitiveRefused:
		body["reason"] = ReasonToolRefused
		body["error"] = toolSubject(outcome.ToolName) + " is marked sensitive by this deployment's tool policy and needs a confirmation this route cannot ask for, so it was not run."
		writeJSON(w, http.StatusUnprocessableEntity, body)
	default:
		// A runtime failure that is a statement about the RUN or the tool, not
		// a server fault, gets its own answer: the generic runtime sentence
		// ("Configuration type is not supported.") named the wrong thing and
		// the 500 told the person to retry.
		if status, reason, sentence, refused := workerRefusal(outcome); refused {
			body["reason"] = reason
			body["error"] = sentence
			writeJSON(w, status, body)
			return
		}
		body["reason"] = "runtime_failure"
		body["error"] = outcome.ErrorMessage
		writeJSON(w, http.StatusInternalServerError, body)
	}
}

// Reasons a tool is not run, beyond unsupported_toolkit and unknown_tool.
const (
	ReasonEffectfulToolUnavailable = "effectful_tool_unavailable"
	ReasonToolRefused              = "tool_refused"
	ReasonUnsupportedTool          = "unsupported_tool"
	ReasonAuthorizationFailed      = "authorization_failed"
)

// toolSubject is "The tool "x"" or, with no name, "This tool".
func toolSubject(name string) string {
	if strings.TrimSpace(name) == "" {
		return "This tool"
	}
	return "The tool " + strconv.Quote(name)
}

// workerRefusal classifies a runtime failure. AUTHORIZATION_FAILED, from any
// worker, is the run's credentials or context (403, with a retry hint): the
// typed POLICY_REFUSED / SENSITIVE_REFUSED statuses are the only policy
// signal. UNSUPPORTED_CAPABILITY says only that this deployment's worker
// cannot run the tool, never WHY, so it is a neutral 422 (it is not "the tool
// changes data": only EFFECT_REFUSED says that).
func workerRefusal(outcome toolkitcalltoolapp.RunOutcome) (status int, reason, sentence string, ok bool) {
	switch {
	case outcome.RunCredentialsRefused():
		return http.StatusForbidden, ReasonAuthorizationFailed,
			"The platform could not authorize this run's credentials or context. Try again; if it persists, ask an administrator.", true
	case outcome.WorkerCannotRunTool():
		return http.StatusUnprocessableEntity, ReasonUnsupportedTool,
			"This deployment's worker cannot run " + lowerFirst(toolSubject(outcome.ToolName)) + ".", true
	}
	return 0, "", "", false
}

// lowerFirst is "the tool \"x\"" / "this tool" inside a sentence.
func lowerFirst(subject string) string {
	return strings.ToLower(subject[:1]) + subject[1:]
}

// WriteError maps a run that never settled. It is the only place a tool-run
// failure becomes a status code, so a caller sees the same code from both
// handlers.
//
// WriteError has no request, so it cannot carry the support reference;
// handlers use WriteRequestError.
func WriteError(w http.ResponseWriter, err error) {
	writeError(w, nil, err)
}

// WriteRequestError is WriteError with the request: its failures are logged
// once with the request's support reference, which the body also carries
// (FU-299; FU-300 was a silent 5xx here).
func WriteRequestError(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, err)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	if status, body, refused := safety.HTTPRefusal(err); refused {
		// The kill switch (ADR-0041 decision 1): 409 execution_suspended, or
		// 503 when the suspension state could not be read. Nothing ran.
		body["ok"] = false
		writeJSON(w, status, body)
		return
	}
	if status, reason, sentence, refused := discoveryRefusal(err); refused {
		writeDiscoveryRefusal(w, r, err, status, reason, sentence)
		return
	}
	var pending *toolkitcalltoolapp.PendingRun
	if refusal, refused := executionapp.AsDispatchRefusal(err); refused {
		// Main refused to prepare the command (a worker egress allowlist
		// that cannot be assembled, shared 0197): the run is already failed
		// with this message, which says what is wrong and who fixes it.
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "reason": strings.ToLower(refusal.Code), "error": refusal.Message,
		})
		return
	}
	switch {
	case errors.As(err, &pending):
		// The execution is durable and STILL RUNNING; the request gave up, not
		// the run. Naming the id is what lets a person find or cancel it.
		writeJSON(w, http.StatusGatewayTimeout, map[string]any{
			"ok":      false,
			"task_id": pending.ExecutionID,
			"reason":  "timeout",
			"error": "the tool did not finish within the bounded wait. It is still running; " +
				"poll the execution named by task_id for its result.",
		})
	case errors.Is(err, toolkitcalltoolapp.ErrToolkitNotVisible):
		writeJSON(w, http.StatusNotFound, map[string]any{
			"ok": false, "error": "toolkit not found",
		})
	case errors.Is(err, executionapp.ErrIdempotencyConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok": false, "reason": "idempotency_conflict", "error": "This request key already belongs to a different tool input.",
		})
	case errors.Is(err, toolkitcalltoolapp.ErrUnsupportedToolkitType):
		// Refused BEFORE admission, so there is no task id to report: nothing
		// was written and nothing ran.
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			// The reason as one sentence for the person reading it; err.Error()
			// is the operator form with the sentinel prefix (UI-DC-1).
			"ok": false, "reason": "unsupported_toolkit",
			"error": toolkitcalltoolapp.UnsupportedToolkitTypeSentence(err),
		})
	case errors.Is(err, toolkitcalltoolapp.ErrInvalidToolRun),
		errors.Is(err, toolkitcalltoolapp.ErrInvalidAuthoritativeToolRunInput):
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "invalid tool-run request",
		})
	case errors.Is(err, toolkitcalltoolapp.ErrToolkitSettingsResolutionUnavailable):
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable,
			faults.New(faults.ToolkitSettingsUnresolved, err), httperr.KeepOKFalse())
	default:
		// The cause is not put on the wire: it is a server fault, not the
		// caller's. It is logged once, with a bounded stack and the support
		// reference the body carries.
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.Unexpected(err), httperr.KeepOKFalse())
	}
}

// Reasons a tool list is not answered (issue 3954).
const (
	ReasonMCPURLMissing         = "mcp_url_missing"
	ReasonDiscoveryFailed       = "discovery_failed"
	ReasonDiscoveryTimeout      = "discovery_timeout"
	ReasonInvalidToolkitSetting = "invalid_toolkit_settings"
	ReasonDiscoveryBusy         = "discovery_busy"
)

// writeDiscoveryRefusal answers a reasoned tool-list refusal. It is logged
// once with the request's support reference, which the body and the header
// carry too: a worker code such as DEPENDENCY_UNAVAILABLE can come from the
// platform's side of the run as well as from the toolkit's server, and the
// reference is how an operator finds which (review of PR 4050).
func writeDiscoveryRefusal(w http.ResponseWriter, r *http.Request, err error, status int, reason, sentence string) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	ref := faults.SupportRef(ctx)
	slog.WarnContext(ctx, "toolkit tool list refused", "reason", reason, "status", status, "support_ref", ref, "err", err)
	body := map[string]any{"ok": false, "reason": reason, "error": sentence}
	if ref != "" {
		w.Header().Set(httperr.SupportRefHeader, ref)
		body["support_ref"] = ref
	}
	writeJSON(w, status, body)
}

// discoveryRefusal classifies a tool-list read that failed for a stated
// reason (issue 3954). The page that opens a toolkit reads its tool list
// without a click, and a 500 with "the tool list did not load" told the
// person neither what was wrong nor what to fix. A worker failure whose code
// is a statement about the toolkit's server or settings gets its own status
// and a sentence that says what to check; an internal or unknown failure
// stays a 500 with the support reference. Every status here is one the
// published contract already lists for the route (403, 422, 503), so no
// client meets a status it does not expect.
func discoveryRefusal(err error) (status int, reason, sentence string, ok bool) {
	if errors.Is(err, toolkitdiscoveryapp.ErrMCPURLMissing) {
		return http.StatusUnprocessableEntity, ReasonMCPURLMissing,
			"This MCP has no server URL, so its tools cannot be listed. Add the URL in the configuration and save.", true
	}
	var failure *toolkitdiscoveryapp.RuntimeFailure
	if !errors.As(err, &failure) {
		return 0, "", "", false
	}
	if failure.Code == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE {
		if reason, sentence, named := mcpCauseRefusal(failure); named {
			return http.StatusServiceUnavailable, reason, sentence, true
		}
	}
	switch failure.Code {
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE:
		return http.StatusServiceUnavailable, ReasonDiscoveryFailed,
			"The toolkit's tools could not be listed: its server, or a service the platform needs for the run, " +
				"did not answer. Check the server URL and that the server is running, then try again; if it " +
				"persists, give an administrator the support reference.", true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEADLINE_EXCEEDED:
		return http.StatusServiceUnavailable, ReasonDiscoveryTimeout,
			"The toolkit's tools could not be listed in time. Try again; if it persists, check that the " +
				"server is running and give an administrator the support reference.", true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT:
		return http.StatusUnprocessableEntity, ReasonInvalidToolkitSetting,
			"The toolkit's saved settings could not be used to list its tools. Check the settings " +
				"(for an MCP, the server URL) and save the toolkit again; if they are right, give an " +
				"administrator the support reference.", true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED,
		runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED:
		return http.StatusForbidden, ReasonAuthorizationFailed,
			"The toolkit's tools could not be listed because its credentials were refused. Check the " +
				"toolkit's credentials or log in again; if it persists, ask an administrator.", true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY:
		return http.StatusUnprocessableEntity, ReasonUnsupportedTool,
			"This deployment's worker cannot list the tools of this toolkit.", true
	case runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESOURCE_EXHAUSTED:
		return http.StatusServiceUnavailable, ReasonDiscoveryBusy,
			"The platform is busy and could not list this toolkit's tools. Try again in a moment.", true
	}
	return 0, "", "", false
}

// mcpCauseRefusal names the cause a worker gave for a failed MCP listing
// (#4053), in the sentences Load Tools uses (mcpregistry). The cause is the
// worker's typed field, never read from message text; one this Main does not
// know, or none (an older worker), is not named and the caller keeps the
// general answer.
//
// There is no cause for "the egress guard refused the host": a refused host
// and a host that does not resolve arrive as the same cause, and so read the
// same in the sentence and in the reason. The answer holds no host name,
// address, certificate or worker text.
func mcpCauseRefusal(failure *toolkitdiscoveryapp.RuntimeFailure) (reason, sentence string, named bool) {
	switch failure.Cause {
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HOST_UNREACHABLE:
		return string(faults.ToolkitMcpHostUnreachable), mcpregistry.UnreachableHostMessage, true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_NOT_TLS:
		return string(faults.ToolkitMcpNotTls), mcpregistry.NotTLSMessage, true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_TLS_UNTRUSTED:
		return string(faults.ToolkitMcpTlsUntrusted), mcpregistry.TLSUntrustedMessage, true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_TIMEOUT:
		// The worker does not send the toolkit's timeout, so the sentence has no number.
		return string(faults.ToolkitMcpTimeout), mcpregistry.TimeoutMessage(0), true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_CONNECTION_REFUSED:
		return string(faults.ToolkitMcpConnectionRefused), mcpregistry.ConnectionRefusedMessage, true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_CONNECTION_CLOSED:
		return string(faults.ToolkitMcpConnectionClosed), mcpregistry.ConnectionClosedMessage, true
	case runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HTTP_STATUS:
		if failure.HTTPStatus < 100 || failure.HTTPStatus > 599 {
			return "", "", false
		}
		return string(faults.ToolkitMcpHttpStatus), mcpregistry.ServerStatusMessage(int(failure.HTTPStatus)), true
	default:
		return "", "", false
	}
}

// WriteUnavailable is the answer where no runtime is composed. The body is
// UNCHANGED from what every deployment returned before this capability existed
// (#126, #340): a deployment with no worker genuinely cannot run a tool, and a
// new sentence there would read as a new failure rather than the same absence.
func WriteUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"ok": false, "error": "indexer service not available",
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
