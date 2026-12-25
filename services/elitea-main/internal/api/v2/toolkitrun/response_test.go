package toolkitrun

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

func TestRecoverableToolRequestHeaderAndConflict(t *testing.T) {
	for _, key := range []string{"browser-request", "../invalid"} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"tool_name":"echo","tool_params":{}}`))
		r.Header.Set("Idempotency-Key", key)
		request, err := DecodeRequest(r, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ToolkitIDFromTestNumber(19))
		if key == "browser-request" {
			if err != nil || request.IdempotencyKey != key {
				t.Fatalf("missing request key: %v", err)
			}
		} else if err == nil {
			t.Fatal("accepted invalid request key")
		}
	}
	recorder := httptest.NewRecorder()
	WriteError(recorder, executionapp.ErrIdempotencyConflict)
	if recorder.Code != http.StatusConflict || decodeBody(t, recorder)["reason"] != "idempotency_conflict" {
		t.Fatalf("conflict response: %s", recorder.Body.String())
	}
}

func decodeBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", recorder.Body.String(), err)
	}
	return body
}

func TestWriteOutcomeMapsEveryStatus(t *testing.T) {
	cases := []struct {
		name     string
		outcome  toolkitcalltoolapp.RunOutcome
		wantCode int
		wantOK   bool
		wantKeys map[string]any
	}{
		{
			name: "ok carries the result as JSON",
			outcome: toolkitcalltoolapp.RunOutcome{
				ExecutionID: "exec-1", Status: toolkitcalltoolapp.RunStatusOK,
				ResultJSON: `{"issues":2}`, ToolName: "list_issues", ToolkitType: "github",
			},
			wantCode: http.StatusOK, wantOK: true,
			wantKeys: map[string]any{"task_id": "exec-1", "tool_name": "list_issues", "toolkit_type": "github"},
		},
		{
			// 200, deliberately. The run reached the tool and the tool answered.
			name: "a tool that raised is a completed run",
			outcome: toolkitcalltoolapp.RunOutcome{
				ExecutionID: "exec-2", Status: toolkitcalltoolapp.RunStatusToolError,
				ErrorMessage: "401 from the provider", ToolName: "list_issues",
			},
			wantCode: http.StatusOK, wantOK: false,
			wantKeys: map[string]any{"error": "401 from the provider"},
		},
		{
			name: "an unsupported toolkit is a 422 naming the reason",
			outcome: toolkitcalltoolapp.RunOutcome{
				ExecutionID: "exec-3", Status: toolkitcalltoolapp.RunStatusUnsupportedToolkit,
				ErrorMessage: "the image does not carry slack", ToolName: "post",
			},
			wantCode: http.StatusUnprocessableEntity, wantOK: false,
			wantKeys: map[string]any{"reason": "unsupported_toolkit", "error": "the image does not carry slack"},
		},
		{
			name: "an unknown tool is a 422 naming the reason",
			outcome: toolkitcalltoolapp.RunOutcome{
				ExecutionID: "exec-4", Status: toolkitcalltoolapp.RunStatusUnknownTool,
				ErrorMessage: "no such tool", ToolName: "nope",
			},
			wantCode: http.StatusUnprocessableEntity, wantOK: false,
			wantKeys: map[string]any{"reason": "unknown_tool"},
		},
		{
			name: "a runtime failure is a 500, not a tool answer",
			outcome: toolkitcalltoolapp.RunOutcome{
				ExecutionID: "exec-5", Status: toolkitcalltoolapp.RunStatusRuntimeFailure,
				ErrorMessage: "The runtime operation failed.", ToolName: "list_issues",
			},
			wantCode: http.StatusInternalServerError, wantOK: false,
			wantKeys: map[string]any{"reason": "runtime_failure"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			WriteOutcome(recorder, testCase.outcome)
			if recorder.Code != testCase.wantCode {
				t.Fatalf("status %d, want %d (%s)", recorder.Code, testCase.wantCode, recorder.Body.String())
			}
			body := decodeBody(t, recorder)
			if body["ok"] != testCase.wantOK {
				t.Fatalf("ok is %v, want %v", body["ok"], testCase.wantOK)
			}
			for key, want := range testCase.wantKeys {
				if body[key] != want {
					t.Fatalf("%s is %v, want %v", key, body[key], want)
				}
			}
		})
	}
}

// A truncated result carries NO body. The worker dropped an oversized encoding
// rather than cutting it, and a `result` key here would make that absence read
// as an empty answer.
func TestWriteOutcomeOmitsATruncatedResultBody(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteOutcome(recorder, toolkitcalltoolapp.RunOutcome{
		ExecutionID: "exec-1", Status: toolkitcalltoolapp.RunStatusOK, Truncated: true,
	})
	body := decodeBody(t, recorder)
	if _, present := body["result"]; present {
		t.Fatalf("a truncated result carried a body: %v", body["result"])
	}
	if body["truncated"] != true {
		t.Fatal("a truncated result did not say so")
	}
}

// The result is relayed as JSON, not as a string holding JSON: a client that
// re-parses a string would be doing this boundary's work.
func TestWriteOutcomeRelaysTheResultAsJSON(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteOutcome(recorder, toolkitcalltoolapp.RunOutcome{
		ExecutionID: "exec-1", Status: toolkitcalltoolapp.RunStatusOK,
		ResultJSON: `{"issues":[{"id":1}]}`,
	})
	body := decodeBody(t, recorder)
	result, ok := body["result"].(map[string]any)
	if !ok {
		t.Fatalf("result is %T, not an object", body["result"])
	}
	if _, present := result["issues"]; !present {
		t.Fatalf("result lost its content: %v", result)
	}
}

// 504, not the legacy 400. The run is durable and STILL GOING; 400 would say
// the caller's request was wrong, and it was not.
func TestWriteErrorReportsAPendingRunAsAGatewayTimeout(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteError(recorder, &toolkitcalltoolapp.PendingRun{ExecutionID: "exec-9"})
	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status %d, want 504", recorder.Code)
	}
	body := decodeBody(t, recorder)
	if body["task_id"] != "exec-9" {
		t.Fatalf("the timeout does not name the execution: %v", body)
	}
	if body["reason"] != "timeout" {
		t.Fatalf("reason is %v", body["reason"])
	}
}

func TestWriteErrorMapsTheRefusals(t *testing.T) {
	cases := map[string]struct {
		err      error
		wantCode int
	}{
		"invisible toolkit":  {toolkitcalltoolapp.ErrToolkitNotVisible, http.StatusNotFound},
		"unrunnable type":    {toolkitcalltoolapp.ErrUnsupportedToolkitType, http.StatusUnprocessableEntity},
		"invalid request":    {toolkitcalltoolapp.ErrInvalidToolRun, http.StatusBadRequest},
		"settings not built": {toolkitcalltoolapp.ErrToolkitSettingsResolutionUnavailable, http.StatusServiceUnavailable},
		"anything else":      {errors.New("boom"), http.StatusInternalServerError},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			WriteError(recorder, testCase.err)
			if recorder.Code != testCase.wantCode {
				t.Fatalf("status %d, want %d", recorder.Code, testCase.wantCode)
			}
			if decodeBody(t, recorder)["ok"] != false {
				t.Fatal("a refusal did not answer ok:false")
			}
		})
	}
}

// An internal fault must never put its cause on the wire.
func TestWriteErrorDoesNotRelayAnInternalCause(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteError(recorder, errors.New("dial tcp 10.0.0.5:5432: connection refused"))
	if strings.Contains(recorder.Body.String(), "10.0.0.5") {
		t.Fatalf("an internal cause reached the wire: %s", recorder.Body.String())
	}
}

// The refusal a deployment with no runtime gives is UNCHANGED, byte for byte,
// from what every deployment answered before this capability existed.
func TestWriteUnavailableIsTheHistoricalRefusal(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteUnavailable(recorder)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", recorder.Code)
	}
	body := decodeBody(t, recorder)
	if body["ok"] != false || body["error"] != "indexer service not available" {
		t.Fatalf("the historical 503 body changed: %v", body)
	}
}

func TestDecodeRequestTakesTheToolkitFromTheRouteFirst(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(
		`{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019"},"tool_name":"list_issues","tool_params":{"repo":"a"}}`))
	decoded, err := DecodeRequest(request, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ToolkitIDFromTestNumber(42))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.ToolkitID != objectids.ToolkitIDFromTestNumber(42) {
		t.Fatalf("toolkit id %v, want the route's 42", decoded.ToolkitID)
	}
	if decoded.ToolName != "list_issues" || string(decoded.Arguments) != `{"repo":"a"}` {
		t.Fatalf("decoded %+v", decoded)
	}
	// test_tool never opts into the desktop's sensitive gate: its runtime
	// context, and so its idempotency identity and what an older worker
	// accepts, stays what it was (toolkitcalltool's pinning test).
	if decoded.SensitiveApproval != nil || decoded.EnforceSensitiveGate {
		t.Fatalf("test_tool asked for the sensitive gate: %+v", decoded)
	}
}

func TestDecodeRequestFallsBackToTheBodyToolkitID(t *testing.T) {
	for name, body := range map[string]string{
		"toolkit_id":         `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019"},"tool_name":"t"}`,
		"id":                 `{"toolkit_config":{"id":"00000000-0000-0000-0000-000000000019"},"tool_name":"t"}`,
		"absent tool_params": `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019"},"tool_name":"t"}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
			decoded, err := DecodeRequest(request, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ToolkitID{})
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if decoded.ToolkitID != objectids.ToolkitIDFromTestNumber(19) {
				t.Fatalf("toolkit id %v", decoded.ToolkitID)
			}
			if string(decoded.Arguments) != `{}` && string(decoded.Arguments) == "" {
				t.Fatalf("arguments %q", decoded.Arguments)
			}
		})
	}
}

// The settings NEVER come from the caller. A body that carries them is decoded
// without them, so the resolver's saved-row settings are the only ones a run
// can use.
func TestDecodeRequestIgnoresCallerSuppliedSettings(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(
		`{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019","settings":{"token":"attacker-supplied"}},"tool_name":"t"}`))
	decoded, err := DecodeRequest(request, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ToolkitID{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Contains(string(decoded.Arguments), "attacker-supplied") {
		t.Fatalf("caller-supplied settings survived decoding: %s", decoded.Arguments)
	}
}

func TestDecodeRequestRefusesABodyItCannotBind(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":                       `{`,
		"no toolkit":                     `{"tool_name":"t"}`,
		"no tool name":                   `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019"}}`,
		"toolkit id is zero":             `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000000"},"tool_name":"t"}`,
		"toolkit id is a number":         `{"toolkit_config":{"toolkit_id":19},"tool_name":"t"}`,
		"toolkit id is a number as text": `{"toolkit_config":{"toolkit_id":"19"},"tool_name":"t"}`,
		"toolkit id is upper case":       `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-00000000001A"},"tool_name":"t"}`,
		"arguments are an array":         `{"toolkit_config":{"toolkit_id":"00000000-0000-0000-0000-000000000019"},"tool_name":"t","tool_params":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
			if _, err := DecodeRequest(request, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ToolkitID{}); err == nil {
				t.Fatal("expected a refusal")
			}
		})
	}
}

func TestDecodeRequestPreservesModelReferenceAndRefusesInlineCredentials(t *testing.T) {
	for _, extra := range []string{`,"llm_model":"saved-model"`, `,"llm_configuration":{"api_key":"secret"}`, `,"mcp_tokens":{"token":"secret"}`} {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"tool_name":"list_issues","tool_params":{"large":9007199254740993}`+extra+`}`))
		decoded, err := DecodeRequest(request, objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ToolkitIDFromTestNumber(19))
		if strings.Contains(extra, "llm_model") {
			if err != nil || decoded.LLMModel != "saved-model" || string(decoded.Arguments) != `{"large":9007199254740993}` {
				t.Fatalf("model reference or arguments lost: %v", err)
			}
		} else if err == nil {
			t.Fatal("inline credential context accepted")
		}
	}
}

func TestWriteAuthorizationRequiredReturnsTypedConflict(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteOutcome(recorder, toolkitcalltoolapp.RunOutcome{ExecutionID: "exec", Status: toolkitcalltoolapp.RunStatusAuthorizationRequired, ToolkitType: "mcp", ToolName: "list", ErrorMessage: executiondomain.ToolkitAuthorizationMessage, AuthorizationRequired: &executiondomain.ToolkitAuthorizationRequired{ToolkitID: "19", ToolkitName: "saved", ToolkitType: "mcp", ServerURL: "https://mcp.example.test/"}})
	if recorder.Code != http.StatusConflict {
		t.Fatal(recorder.Code)
	}
	body := decodeBody(t, recorder)
	if body["reason"] != "authorization_required" || body["authorization_required"].(map[string]any)["toolkit_id"] != "19" {
		t.Fatal("typed challenge lost")
	}
}

func TestDecodeAuthorizationReferenceAndBoundedModelSettings(t *testing.T) {
	reference := strings.Repeat("a", 43)
	body := `{"tool_name":"list","tool_params":{},"mcp_authorization_reference":"` + reference + `","llm_model":"selected","llm_settings":{"temperature":0.6,"max_tokens":-1,"reasoning_effort":"medium"}}`
	request, err := DecodeRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ToolkitIDFromTestNumber(19))
	if err != nil || request.MCPAuthorizationReference != reference || string(request.LLMSettings) != `{"temperature":0.6,"max_tokens":-1,"reasoning_effort":"medium"}` {
		t.Fatalf("reference/model settings lost: %v", err)
	}
	for _, settings := range []string{`{"api_key":"secret"}`, `{"temperature":3}`, `{"max_tokens":-2}`, `{"reasoning_effort":"arbitrary"}`} {
		invalid := strings.Replace(body, `{"temperature":0.6,"max_tokens":-1,"reasoning_effort":"medium"}`, settings, 1)
		if _, err := DecodeRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(invalid)), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ToolkitIDFromTestNumber(19)); err == nil {
			t.Fatal("unbounded or credential model settings accepted")
		}
	}
}
