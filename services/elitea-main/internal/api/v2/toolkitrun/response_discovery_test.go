package toolkitrun

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
			http.StatusServiceUnavailable, ReasonDiscoveryFailed, "could not be reached"},
		{&toolkitdiscoveryapp.RuntimeFailure{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEADLINE_EXCEEDED},
			http.StatusServiceUnavailable, ReasonDiscoveryTimeout, "did not answer in time"},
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
