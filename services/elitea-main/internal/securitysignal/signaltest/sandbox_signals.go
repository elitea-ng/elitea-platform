package signaltest

// The sandbox signals (ADR-0058 E3.8 #2380, E3.9 #2381). Two producers:
//
//   - the worker raises sandbox.resource_kill (kind memory or time) and
//     sandbox.violation (reason policy_kill) where it classifies the
//     supervisor's failure code (libs/rust/agent-runtime
//     security_signals::sandbox_failure), and sends each as a
//     SecuritySignalV1 frame that the store maps with
//     securitysignal.DeriveWorkerSignal;
//   - the sandbox supervisor reports a peer identity refusal as
//     sandbox.violation (reason peer_identity) over
//     SecuritySignalService.Report (services/elitea-worker-rust
//     src/sandbox/signal_report.rs), stored through Ingester.IngestReported,
//     the path the report sink takes after the service validated it.
//
// The journey puts the markers in every string either path carries: the
// labels, and the tool and toolkit fields of a frame, which the worker never
// sets for these types.

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "sandbox-signals", Trigger: triggerSandboxSignals})
}

func triggerSandboxSignals(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	frame := func(signalType string, labels ...string) runtimesignal.WorkerSignal {
		return runtimesignal.WorkerSignal{
			ExecutionID: "0123456789abcdef0123456789abcdef", Generation: 1,
			EventID: uuid.NewString(),
			Type:    signalType, Disposition: "blocked", Confidence: "high",
			Labels:   labels,
			ToolName: m.ToolResult, ToolkitType: m.Secret,
			OccurredAt: time.Now().UTC(),
		}
	}
	frames := []runtimesignal.WorkerSignal{
		frame("sandbox.resource_kill", "kind:memory", "purpose:code_tool", "kind:"+m.Prompt),
		frame("sandbox.resource_kill", "kind:time", "purpose:code_node", m.ToolResult),
		frame("sandbox.violation", "reason:policy_kill", "purpose:skill_script", "reason:"+m.Secret),
	}
	inputs := make([]securitysignal.Input, 0, len(frames)+1)
	for _, s := range frames {
		in, err := securitysignal.DeriveWorkerSignal(s, fixtureProject, securitysignal.AttributionStaleLease)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, in)
	}
	ids, err := ingest(ctx, env, inputs)
	if err != nil {
		return nil, err
	}
	// The supervisor's report: no project, no person, no client key.
	reported := securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().Add(-time.Minute).UTC(),
		Type: "sandbox.violation", Disposition: securitysignal.DispositionBlocked,
		Labels: []string{"reason:peer_identity", "reason:" + m.Prompt},
		Origin: securitysignal.OriginServer,
		Actor:  securitysignal.InputActor{Type: "unknown"},
	}
	if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error {
		return env.Ingester.IngestReported(ctx, tx, []securitysignal.Input{reported})
	}); err != nil {
		return nil, err
	}
	return append(ids, reported.EventID), nil
}
