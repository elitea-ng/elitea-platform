package toolkitrun

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	toolkitdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// Issue 3954: a tool-list read the worker settled as failed for a stated
// reason answers that reason, not the 500 "the tool list did not load".
func TestWriteErrorAnswersAFailedDiscoveryWithItsReason(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		reason string
		says   string
	}{
		{toolkitdiscoveryapp.ErrMCPURLMissing, http.StatusUnprocessableEntity, ReasonMCPURLMissing, "no server URL"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE},
			http.StatusServiceUnavailable, ReasonDiscoveryFailed, "did not answer"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEADLINE_EXCEEDED},
			http.StatusServiceUnavailable, ReasonDiscoveryTimeout, "in time"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT},
			http.StatusUnprocessableEntity, ReasonInvalidToolkitSetting, "saved settings"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED},
			http.StatusForbidden, ReasonAuthorizationFailed, "credentials"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY},
			http.StatusUnprocessableEntity, ReasonUnsupportedTool, "cannot list"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_RESOURCE_EXHAUSTED},
			http.StatusServiceUnavailable, ReasonDiscoveryBusy, "busy"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			WriteError(recorder, fmt.Errorf("discover: %w", tc.err))
			var body map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			message, _ := body["error"].(string)
			if recorder.Code != tc.status || body["reason"] != tc.reason || body["ok"] != false || !strings.Contains(message, tc.says) {
				t.Fatalf("%d %v", recorder.Code, body)
			}
		})
	}
}

// A worker failure that names no cause the person can act on stays a server
// fault: 500 with the support reference.
func TestWriteErrorKeepsAnInternalDiscoveryFailureA500(t *testing.T) {
	for _, code := range []runtimev1.RuntimeErrorCodeV1{
		runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSPECIFIED,
		runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL,
	} {
		recorder := httptest.NewRecorder()
		WriteError(recorder, &toolkitdiscoveryapp.RuntimeFailure{Code: code})
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("%s: %d %s", code, recorder.Code, recorder.Body.String())
		}
	}
}

// Review of PR 4050: a reasoned refusal is still logged and carries the
// support reference, because a code such as DEPENDENCY_UNAVAILABLE can come
// from the platform's side of the run.
func TestAReasonedDiscoveryRefusalCarriesTheSupportReference(t *testing.T) {
	const ref = "sr-0123456789abcdef"
	request := httptest.NewRequest(http.MethodGet, "/toolkit_available_tools/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", nil)
	request = request.WithContext(faults.WithSupportRef(request.Context(), ref))
	recorder := httptest.NewRecorder()
	WriteRequestError(recorder, request, &toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE})
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["support_ref"] != ref || recorder.Header().Get(httperr.SupportRefHeader) != ref || body["reason"] != ReasonDiscoveryFailed {
		t.Fatalf("%d %v %v", recorder.Code, recorder.Header(), body)
	}
}

// #4053: the typed cause a worker sends for a failed MCP listing is answered
// with the sentence Load Tools uses for the same cause, under a reason of its
// own, and never with anything the worker or the transport said.
func TestWriteErrorNamesTheCauseOfAFailedMCPListing(t *testing.T) {
	dependency := runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE
	cause := func(c runtimev1.ToolkitDiscoveryCauseV1, status uint32) error {
		return &toolkitdiscoveryapp.RuntimeFailure{Code: dependency, Cause: c, HTTPStatus: status}
	}
	for _, tc := range []struct {
		name     string
		err      error
		reason   faults.Code
		sentence string
	}{
		{"host", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HOST_UNREACHABLE, 0),
			faults.ToolkitMcpHostUnreachable, mcpregistry.UnreachableHostMessage},
		{"not tls", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_NOT_TLS, 0),
			faults.ToolkitMcpNotTls, mcpregistry.NotTLSMessage},
		{"certificate", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_TLS_UNTRUSTED, 0),
			faults.ToolkitMcpTlsUntrusted, mcpregistry.TLSUntrustedMessage},
		{"timeout", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_TIMEOUT, 0),
			faults.ToolkitMcpTimeout, mcpregistry.TimeoutMessage(0)},
		{"refused", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_CONNECTION_REFUSED, 0),
			faults.ToolkitMcpConnectionRefused, mcpregistry.ConnectionRefusedMessage},
		{"closed", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_CONNECTION_CLOSED, 0),
			faults.ToolkitMcpConnectionClosed, mcpregistry.ConnectionClosedMessage},
		{"404", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HTTP_STATUS, 404),
			faults.ToolkitMcpHttpStatus, mcpregistry.ServerStatusMessage(404)},
		{"503", cause(runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HTTP_STATUS, 503),
			faults.ToolkitMcpHttpStatus, mcpregistry.ServerStatusMessage(503)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			WriteError(recorder, fmt.Errorf("discover: %w", tc.err))
			var body map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != http.StatusServiceUnavailable || body["reason"] != string(tc.reason) ||
				body["error"] != tc.sentence || body["ok"] != false {
				t.Fatalf("%d %v", recorder.Code, body)
			}
		})
	}
}

// The security rule: the egress guard's refusal and a name that does not
// resolve are one cause on the wire, so they read the same here, in the
// sentence, the reason and the status.
func TestAHostTheGuardRefusesReadsAsAHostThatDoesNotResolve(t *testing.T) {
	// There is no wire value for a refusal: the worker sends HOST_UNREACHABLE
	// for both, and this Main has one answer for it.
	answer := func() (int, string, string) {
		status, reason, sentence, ok := discoveryRefusal(&toolkitdiscoveryapp.RuntimeFailure{
			Code:  runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE,
			Cause: runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HOST_UNREACHABLE,
		})
		if !ok {
			t.Fatal("the cause was not named")
		}
		return status, reason, sentence
	}
	status, reason, sentence := answer()
	if status != http.StatusServiceUnavailable || reason != string(faults.ToolkitMcpHostUnreachable) {
		t.Fatalf("%d %s", status, reason)
	}
	// It says the host may not resolve OR may not be one the deployment connects to, and nothing else.
	for _, leak := range []string{"internal", "private", "refused by", "egress", "allowlist", "127.", "10."} {
		if strings.Contains(strings.ToLower(sentence), leak) {
			t.Errorf("the sentence names %q: %s", leak, sentence)
		}
	}
	if sentence != mcpregistry.UnreachableHostMessage {
		t.Fatalf("not the Load Tools sentence: %s", sentence)
	}
}

// An older worker sends no cause, and a cause this Main does not know (or a
// status that is not one) is not named: today's answer stays.
func TestAnUnnamedCauseKeepsTheGeneralDiscoveryAnswer(t *testing.T) {
	dependency := runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE
	for name, failure := range map[string]*toolkitdiscoveryapp.RuntimeFailure{
		"no cause":         {Code: dependency},
		"unknown cause":    {Code: dependency, Cause: runtimev1.ToolkitDiscoveryCauseV1(99)},
		"status of zero":   {Code: dependency, Cause: runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HTTP_STATUS},
		"status too large": {Code: dependency, Cause: runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_HTTP_STATUS, HTTPStatus: 99999},
	} {
		t.Run(name, func(t *testing.T) {
			status, reason, _, ok := discoveryRefusal(failure)
			if !ok || status != http.StatusServiceUnavailable || reason != ReasonDiscoveryFailed {
				t.Fatalf("%d %s %v", status, reason, ok)
			}
		})
	}
	// A cause on any other code is not read.
	status, reason, _, _ := discoveryRefusal(&toolkitdiscoveryapp.RuntimeFailure{
		Code:  runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INVALID_INPUT,
		Cause: runtimev1.ToolkitDiscoveryCauseV1_TOOLKIT_DISCOVERY_CAUSE_V1_NOT_TLS,
	})
	if status != http.StatusUnprocessableEntity || reason != ReasonInvalidToolkitSetting {
		t.Fatalf("%d %s", status, reason)
	}
}
