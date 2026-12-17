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
	request := httptest.NewRequest(http.MethodGet, "/toolkit_available_tools/prompt_lib/1/2", nil)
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
