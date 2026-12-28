package toolkitcalltool

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// RuntimeContext carries policy independently of toolkit settings and arguments.
// Credential values are never accepted in this immutable document.
type RuntimeContext struct {
	LLMConfiguration  json.RawMessage           `json:"llm_configuration,omitempty"`
	ToolkitSecurity   *guardrails.RuntimePolicy `json:"toolkit_security"`
	LLMModel          string                    `json:"llm_model,omitempty"`
	MCPTokenReference *MCPTokenReference        `json:"mcp_token_reference,omitempty"`
	// SensitiveGate and SensitiveActionApproval are the desktop's remote
	// toolkit call's, and ONLY its (ADR-0029 decision 5b). SensitiveGate
	// "enforce" tells the worker to refuse a tool the toolkit_security policy
	// marks sensitive unless SensitiveActionApproval records the caller's
	// confirmation. Every other producer (test_tool, the MCP toolkit run, the
	// code platform's native operations, index start) sends neither key, so
	// its runtime context, and therefore its idempotency identity, is byte for
	// byte what it was before these keys existed, and a worker built before
	// them (which refuses an unknown key) still accepts it.
	SensitiveGate           string                   `json:"sensitive_gate,omitempty"`
	SensitiveActionApproval *SensitiveActionApproval `json:"sensitive_action_approval,omitempty"`
}

// SensitiveGateEnforce is the one SensitiveGate value.
const SensitiveGateEnforce = "enforce"

// ApprovalSourceUserConfirmation is a remote toolkit call whose caller
// confirmed this sensitive call (ADR-0029 decision 5b), the desktop's answer
// to the same approval a chat turn pauses for.
const ApprovalSourceUserConfirmation = "user_confirmation"

// SensitiveActionApproval records who approved a sensitive call and when.
type SensitiveActionApproval struct {
	Source     string `json:"source"`
	ApprovedAt string `json:"approved_at,omitempty"`
}

func (a *SensitiveActionApproval) valid() bool {
	if a == nil {
		return true
	}
	return a.Source == ApprovalSourceUserConfirmation &&
		a.ApprovedAt != "" && len(a.ApprovedAt) <= 64 && utf8.ValidString(a.ApprovedAt) &&
		!strings.ContainsAny(a.ApprovedAt, "\x00\r\n")
}

// validSensitiveGate: an approval only travels with the gate it answers.
func validSensitiveGate(gate string, approval *SensitiveActionApproval) bool {
	switch gate {
	case "":
		return approval == nil
	case SensitiveGateEnforce:
		return approval.valid()
	default:
		return false
	}
}

func (a *SensitiveActionApproval) clone() *SensitiveActionApproval {
	if a == nil {
		return nil
	}
	copied := *a
	return &copied
}

func validRuntimeContext(raw []byte) bool {
	if !validBoundedJSONObject(raw) {
		return false
	}
	var value RuntimeContext
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil || value.ToolkitSecurity == nil {
		return false
	}
	if decoder.Decode(new(any)) != io.EOF {
		return false
	}
	if len(value.LLMModel) > maxAdmissionStringBytes || !utf8.ValidString(value.LLMModel) || strings.ContainsAny(value.LLMModel, "\x00\r\n") || value.LLMModel != strings.TrimSpace(value.LLMModel) {
		return false
	}
	if value.MCPTokenReference != nil && !value.MCPTokenReference.valid() {
		return false
	}
	if !validSensitiveGate(value.SensitiveGate, value.SensitiveActionApproval) {
		return false
	}
	if !validModelSettings(value.LLMConfiguration) {
		return false
	}
	policy := value.ToolkitSecurity
	return policy.BlockedToolkits != nil && policy.BlockedTools != nil && policy.SensitiveTools != nil
}

// MCPTokenReference binds an opaque immutable grant to the saved toolkit resource.
type MCPTokenReference struct {
	Reference string              `json:"reference"`
	Revision  int64               `json:"revision"`
	ToolkitID objectids.ToolkitID `json:"toolkit_id"`
	Resource  string              `json:"resource"`
}

func (r MCPTokenReference) valid() bool {
	return validMCPReference(r.Reference) && r.Revision > 0 && r.ToolkitID.Valid() && len(r.Resource) > 0 && len(r.Resource) <= 4096 && !strings.ContainsAny(r.Resource, "\x00\r\n")
}
func validMCPReference(reference string) bool {
	if len(reference) != 43 {
		return false
	}
	for _, value := range reference {
		if (value < 'a' || value > 'z') && (value < 'A' || value > 'Z') && (value < '0' || value > '9') && value != '_' && value != '-' {
			return false
		}
	}
	return true
}

func validModelSettings(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	if len(raw) > 4096 {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for key, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
		switch key {
		case "temperature":
			var number float64
			if json.Unmarshal(value, &number) != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > 2 {
				return false
			}
		case "max_tokens":
			var number int64
			if json.Unmarshal(value, &number) != nil || number < -1 || number > 1048576 {
				return false
			}
		case "reasoning_effort":
			var text string
			if json.Unmarshal(value, &text) != nil {
				return false
			}
			switch text {
			// auto and off are the ADR-0038 canonical values.
			case "auto", "off", "none", "minimal", "low", "medium", "high", "xhigh", "max":
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}
