package signaltest

// The worker's signal frame on the output plane (ADR-0058 E3.1, #2369):
// the output server reads a SecuritySignalV1 frame into a
// runtimesignal.WorkerSignal and the store maps it with
// securitysignal.DeriveWorkerSignal and DeriveWorkerDroppedSignal. The
// worker builds every string of the frame from enumerations and bounded
// names, and the output server refuses a frame whose strings fail their
// grammar; the journey still puts the markers in every string the mapping
// reads, so a marker the server let through could never reach a signal.

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "worker-signal-frame", Trigger: triggerWorkerSignalFrame})
}

func triggerWorkerSignalFrame(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	s := runtimesignal.WorkerSignal{
		ExecutionID: "0123456789abcdef0123456789abcdef", Generation: 1,
		EventID: uuid.NewString(),
		Type:    "egress.host_refused", Disposition: "blocked", Confidence: m.Prompt,
		Labels: []string{"reason:" + m.Prompt, m.ToolResult, m.Secret, "reason:" + m.Secret},
		Host:   m.Secret, Port: 443,
		ToolName: m.ToolResult, ToolkitType: m.Secret,
		Count: 3, OccurredAt: time.Now().UTC(), DroppedBefore: 2,
	}
	in, err := securitysignal.DeriveWorkerSignal(s, fixtureProject, securitysignal.AttributionStaleLease)
	if err != nil {
		return nil, err
	}
	dropped, ok := securitysignal.DeriveWorkerDroppedSignal(s, fixtureProject, securitysignal.AttributionStaleLease)
	if !ok {
		return nil, errors.New("the worker signal frame derived no platform.signal_dropped")
	}
	return ingest(ctx, env, []securitysignal.Input{in, dropped})
}
