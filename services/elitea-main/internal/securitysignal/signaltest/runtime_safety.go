package signaltest

// The runtime safety producer in the no-content journey (ADR-0058 E3.7a
// #2377, E3.7b #2378, E3.7c #2379): the rejected approval and the breaker
// trip derived from their audit events, the cap stop and the suspension
// start and end through the safety signal hook, and the failed kill switch
// self-test. Every free string each producer sees carries a marker text:
// the approval's reason codes, interrupt and response ids and tool names,
// the trip's reason codes and tool name, the suspension's reason and
// detail, the cap's name.

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "runtime-safety", Trigger: triggerRuntimeSafety})
}

func triggerRuntimeSafety(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	approval := securityaudit.SecurityEvent{
		ID: "0190a6c8-0000-7000-8000-00000000e377", Type: securityaudit.TypeAgentApproval,
		Action: securitysignal.ApprovalRejectedAction, PrincipalRef: "user:" + objectids.UserIDFromTestNumber(1).String(),
		Reasons:     []string{"path:interrupt", "origin:manual", "guardrail:" + m.PromptText(), m.SecretText()},
		ExecutionID: "exec-runtime-safety", InvocationID: m.ToolResultText(), ResourceID: m.PromptText(),
		ToolName: m.ToolResultText(), ToolkitName: m.SecretText(),
		ArgumentsDigest: "sha256:" + fmt.Sprintf("%064x", 7),
	}.InProject(uuid.UUID(Project))
	trip := securityaudit.SecurityEvent{
		ID: "0190a6c8-0000-7000-8000-00000000e378", Type: securityaudit.TypeAgentBreaker,
		Action: securitysignal.BreakerTrippedAction, PrincipalRef: "system:agent_breaker",
		Reasons: []string{"rule:tool_failure_streak", "observed:6", "threshold:5", "unit:consecutive_failures",
			"tier:" + m.PromptText(), m.SecretText()},
		ResourceType: "agent", ResourceID: Application.String(), ExecutionID: "exec-runtime-safety", ToolName: m.ToolResultText(),
	}.InProject(uuid.UUID(Project))
	inputs := append(securitysignal.DeriveRuntimeSafetySignals(approval), securitysignal.DeriveRuntimeSafetySignals(trip)...)
	if len(inputs) != 3 {
		return nil, fmt.Errorf("the runtime safety producer derived %d signals from the approval and the trip, want 3", len(inputs))
	}
	if failed, ok := securitysignal.DeriveSelfTestFailedSignal(securitysignal.SelfTestFailure{
		SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](9), Reason: safety.SelfTestFailureLeftActive,
	}); ok {
		inputs = append(inputs, failed)
	}
	ids, err := ingest(ctx, env, inputs)
	if err != nil {
		return nil, err
	}
	// The hook's facts, each in its own transaction as the repositories
	// run them.
	hook := securitysignal.SafetySignals(env.Ingester)
	suspension := safety.Suspension{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](9001), Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: Project, ApplicationID: Application},
		Reason: m.PromptText(), Source: safety.SourceManual, ResumeRequires: safety.ResumeAnyAdmin,
		Detail: map[string]any{"tool_name": m.ToolResultText(), "note": m.SecretText()},
	}
	stop := safety.CapStop{
		Source: safety.CapStopWorker, ProjectID: Project, ExecutionID: "exec-runtime-safety", Generation: 1, Cap: "max_tool_calls",
	}
	changes := []safety.SuspensionChange{
		{Phase: safety.SuspensionStart, Suspension: suspension, ActorID: objectids.UserIDFromTestNumber(1)},
		{Phase: safety.SuspensionEnd, Suspension: suspension, ActorID: objectids.UserIDFromTestNumber(1)},
	}
	if in, ok := securitysignal.DeriveCapReachedSignal(stop); ok {
		if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error { return hook.CapStopped(ctx, tx, stop) }); err != nil {
			return nil, fmt.Errorf("cap stop: %w", err)
		}
		ids = append(ids, in.EventID)
	}
	for _, change := range changes {
		in, ok := securitysignal.DeriveSuspensionSignal(change)
		if !ok {
			return nil, fmt.Errorf("the suspension %s derived no signal", change.Phase)
		}
		if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error { return hook.SuspensionChanged(ctx, tx, change) }); err != nil {
			return nil, fmt.Errorf("suspension %s: %w", change.Phase, err)
		}
		ids = append(ids, in.EventID)
	}
	return ids, nil
}
