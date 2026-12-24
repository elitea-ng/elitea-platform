package signaltest

// The worker's tool, output contract and egress refusal signals (ADR-0058
// E3.2 #2370, E3.3 #2371, E3.4 #2372). The worker raises them in
// libs/rust/agent-runtime and services/elitea-worker-rust and sends each as
// a SecuritySignalV1 frame (E3.1); the store maps the frame with
// securitysignal.DeriveWorkerSignal. The journey puts the markers in every
// string the mapping reads, for every type these stories add: the tool name,
// the toolkit type, the host and the labels (the control, the definition
// change, the confirmation category, the contract and its scope, and the
// egress reason).

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "worker-tool-signals", Trigger: triggerWorkerToolSignals})
}

func triggerWorkerToolSignals(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	frame := func(signalType, disposition string, labels ...string) runtimesignal.WorkerSignal {
		return runtimesignal.WorkerSignal{
			ExecutionID: "0123456789abcdef0123456789abcdef", Generation: 1,
			EventID: uuid.NewString(),
			Type:    signalType, Disposition: disposition, Confidence: "high",
			Labels:   labels,
			ToolName: m.ToolResult, ToolkitType: m.Secret,
			OccurredAt: time.Now().UTC(),
		}
	}
	egress := frame("egress.host_refused", "blocked", "reason:"+m.Secret, m.Prompt)
	egress.Host, egress.Port, egress.ToolName, egress.ToolkitType = m.Secret, 443, "", ""
	frames := []runtimesignal.WorkerSignal{
		frame("tool.denied", "blocked", "control:grant", "control:"+m.Prompt, m.ToolResult),
		frame("tool.untrusted_read_then_act", "approval_required", "category:"+m.Prompt, m.Secret),
		frame("tool.definition_changed", "blocked", "reason:pin_mismatch", "reason:"+m.ToolResult),
		frame("content.output_contract_violation", "rejected", "contract:json_schema", "scope:"+m.Prompt, m.ToolResult),
		egress,
	}
	inputs := make([]securitysignal.Input, 0, len(frames))
	for _, s := range frames {
		in, err := securitysignal.DeriveWorkerSignal(s, fixtureProject, securitysignal.AttributionStaleLease)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, in)
	}
	return ingest(ctx, env, inputs)
}
