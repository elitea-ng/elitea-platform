package toolkitcalltool

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurations "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	indexing "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"testing"
)

type contextToolkitReader struct{}

func (contextToolkitReader) GetCurrentToolkit(_ context.Context, project objectids.ProjectID, actor objectids.UserID, toolkit objectids.ToolkitID) (indexing.CurrentToolkitSnapshot, bool, error) {
	if project != objectids.ProjectIDFromTestNumber(7) || actor != objectids.UserIDFromTestNumber(42) || toolkit != objectids.ToolkitIDFromTestNumber(19) {
		return indexing.CurrentToolkitSnapshot{}, false, errors.New("unexpected scope")
	}
	return indexing.CurrentToolkitSnapshot{ID: objectids.ToolkitIDFromTestNumber(19), Type: "github", Name: "saved", Settings: map[string]any{"url": "https://example.test"}}, true, nil
}

type contextSettings struct{ t *testing.T }

func (s contextSettings) Resolve(_ context.Context, request configurations.CurrentToolkitSettingsRequest) (map[string]any, error) {
	if request.Mode != configurations.CurrentToolkitSettingsReferenceMode {
		s.t.Fatal("credentials were requested before claim")
	}
	return request.Settings, nil
}

type contextGuardrails struct{ err error }

func (s contextGuardrails) ResolveCurrentAgentGuardrails(context.Context) (guardrails.Policy, error) {
	return guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"delete_file"}}, SensitiveTools: map[string][]string{"*": {"create_file"}}}), s.err
}
func TestResolverFreezesActualPolicyAndRefusesPolicyFailure(t *testing.T) {
	for _, failure := range []error{nil, errors.New("database unavailable"), context.Canceled} {
		resolver, err := NewCurrentAuthoritativeInputResolver(contextToolkitReader{}, contextSettings{t}, contextGuardrails{failure})
		if err != nil {
			t.Fatal(err)
		}
		request := RunRequest{RequestID: "context-retry", ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(42), ToolkitID: objectids.ToolkitIDFromTestNumber(19), ToolName: "list_issues", Arguments: json.RawMessage(`{"number":9007199254740993,"nested":{"empty":[]}}`)}
		inputs, err := resolver.Resolve(context.Background(), request)
		if failure != nil {
			if err == nil {
				t.Fatal("policy failure admitted unguarded inputs")
			}
			if errors.Is(failure, context.Canceled) && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var value RuntimeContext
		if json.Unmarshal(inputs.RuntimeContext, &value) != nil || !validRuntimeContext(inputs.RuntimeContext) {
			t.Fatal("invalid runtime context")
		}
		if value.ToolkitSecurity.BlockedTools["github"][0] != "deletefile" || value.ToolkitSecurity.SensitiveTools["*"][0] != "createfile" {
			t.Fatal("saved guardrails lost")
		}
		if string(inputs.Arguments) != string(request.Arguments) {
			t.Fatal("arguments changed")
		}
		// Demo issue 6: the tool-call record names the toolkit by the same
		// runtime name the worker receives in `toolkit_name`.
		if inputs.ToolkitName != toolkitName("saved", "github") || inputs.ToolkitName == "" {
			t.Fatalf("toolkit name = %q", inputs.ToolkitName)
		}
	}
}
func TestRuntimeContextRejectsMissingPolicyAndCredentialMaterial(t *testing.T) {
	for _, raw := range []string{`{}`, `{"toolkit_security":null}`, `{"toolkit_security":{}}`, `{"toolkit_security":{"blocked_toolkits":[],"blocked_tools":{},"sensitive_tools":{}},"mcp_tokens":{"token":"secret"}}`} {
		inputs := testInputs()
		inputs.RuntimeContext = json.RawMessage(raw)
		if _, _, err := newTestFactory(t).Build(context.Background(), inputs); err == nil {
			t.Fatalf("accepted unsafe context %s", raw)
		}
	}
}
func TestRuntimeContextCarriesAnApprovalOnlyWithTheGate(t *testing.T) {
	const policy = `"toolkit_security":{"blocked_toolkits":[],"blocked_tools":{},"sensitive_tools":{}}`
	for raw, want := range map[string]bool{
		`{` + policy + `}`: true,
		`{` + policy + `,"sensitive_gate":"enforce"}`: true,
		`{` + policy + `,"sensitive_gate":"enforce","sensitive_action_approval":{"source":"user_confirmation","approved_at":"2026-10-08T12:00:00Z"}}`: true,
		`{` + policy + `,"sensitive_action_approval":{"source":"user_confirmation","approved_at":"2026-10-08T12:00:00Z"}}`:                            false,
		`{` + policy + `,"sensitive_gate":"enforce","sensitive_action_approval":{"source":"user_confirmation"}}`:                                      false,
		`{` + policy + `,"sensitive_gate":"enforce","sensitive_action_approval":{"source":"configuration_test"}}`:                                     false,
		`{` + policy + `,"sensitive_gate":"off"}`: false,
	} {
		if got := validRuntimeContext([]byte(raw)); got != want {
			t.Errorf("validRuntimeContext(%s) = %v, want %v", raw, got, want)
		}
	}
	approval := &SensitiveActionApproval{Source: ApprovalSourceUserConfirmation, ApprovedAt: "2026-10-08T12:00:00Z"}
	if (RunRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(1), ToolName: "t", SensitiveApproval: approval}).Validate() == nil {
		t.Fatal("an approval without the gate must not validate")
	}
	if (RunRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(1), ToolName: "t", EnforceSensitiveGate: true,
		SensitiveApproval: &SensitiveActionApproval{Source: "anyone"}}).Validate() == nil {
		t.Fatal("an unknown approval source must not validate")
	}
}

// preDesktopRuntimeContext is RuntimeContext as it was before the desktop's
// remote toolkit call (ADR-0029 decision 5b) added its keys.
type preDesktopRuntimeContext struct {
	LLMConfiguration  json.RawMessage           `json:"llm_configuration,omitempty"`
	ToolkitSecurity   *guardrails.RuntimePolicy `json:"toolkit_security"`
	LLMModel          string                    `json:"llm_model,omitempty"`
	MCPTokenReference *MCPTokenReference        `json:"mcp_token_reference,omitempty"`
}

// A run that does not opt into the sensitive gate (test_tool, the MCP toolkit
// run, the code platform, index start) produces the runtime context it
// produced before the gate existed, byte for byte: a worker that refuses an
// unknown key still accepts it during a rolling deploy, and its idempotency
// identity does not move.
func TestRuntimeContextIsUnchangedForRunsWithoutTheGate(t *testing.T) {
	resolver, err := NewCurrentAuthoritativeInputResolver(contextToolkitReader{}, contextSettings{t}, contextGuardrails{})
	if err != nil {
		t.Fatal(err)
	}
	request := RunRequest{RequestID: "pin", ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(42), ToolkitID: objectids.ToolkitIDFromTestNumber(19), ToolName: "list_issues",
		Arguments: json.RawMessage(`{}`), LLMModel: "gpt-x", LLMSettings: json.RawMessage(`{"temperature":0.5}`)}
	inputs, err := resolver.Resolve(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := contextGuardrails{}.ResolveCurrentAgentGuardrails(context.Background())
	runtimePolicy := policy.Runtime()
	want, err := json.Marshal(preDesktopRuntimeContext{
		ToolkitSecurity: &runtimePolicy, LLMModel: "gpt-x", LLMConfiguration: json.RawMessage(`{"temperature":0.5}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(inputs.RuntimeContext) != string(want) {
		t.Fatalf("runtime context changed:\n got %s\nwant %s", inputs.RuntimeContext, want)
	}

	request.EnforceSensitiveGate = true
	request.SensitiveApproval = &SensitiveActionApproval{Source: ApprovalSourceUserConfirmation, ApprovedAt: "2026-10-08T12:00:00Z"}
	gated, err := resolver.Resolve(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var value RuntimeContext
	if json.Unmarshal(gated.RuntimeContext, &value) != nil || value.SensitiveGate != SensitiveGateEnforce ||
		value.SensitiveActionApproval == nil || !validRuntimeContext(gated.RuntimeContext) {
		t.Fatalf("gated runtime context = %s", gated.RuntimeContext)
	}
}

func TestContextSnapshotIsIndependentAndChangesIdempotency(t *testing.T) {
	original := testInputs()
	cloned := original.Clone()
	cloned.RuntimeContext[0] = 'x'
	if original.RuntimeContext[0] != '{' {
		t.Fatal("clone aliases runtime context")
	}
	service := &RunService{}
	request := RunRequest{RequestID: "context-retry", ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(42), ToolkitID: objectids.ToolkitIDFromTestNumber(19), ToolName: "list_issues", Arguments: json.RawMessage(`{}`)}
	before, err := service.idempotencyKey(request, original)
	if err != nil {
		t.Fatal(err)
	}
	original.RuntimeContext = json.RawMessage(`{"toolkit_security":{"blocked_toolkits":["github"],"blocked_tools":{},"sensitive_tools":{}}}`)
	after, err := service.idempotencyKey(request, original)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("changed policy reused previous tool result")
	}
}
