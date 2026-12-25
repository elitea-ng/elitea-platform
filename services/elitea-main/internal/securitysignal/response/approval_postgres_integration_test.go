package response_test

// The approval escalation (ADR-0058 E5.14b, issue 2676) against a real
// PostgreSQL with a fake clock: a rule that binds require_approval starts
// an escalation; the approval policy of a run admitted while it is active
// is escalated, the policy of a run admitted before it started or after it
// ended is the old one, and a run in flight keeps the policy it was
// admitted under. The escalation ends at its expiry, writes no governance
// entry, and each start and end is a signal and an audit event.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerapprovalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerdelegation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
)

type unsavedSettings struct{}

func (unsavedSettings) Get(context.Context) (platformconfig.ApprovalPolicySettings, error) {
	return platformconfig.DefaultApprovalPolicySettings(), nil
}

type noInputs struct{}

func (noInputs) InputEntries(context.Context, string, []string) (map[string][]byte, error) {
	return map[string][]byte{}, nil
}

type noTiers struct{}

func (noTiers) AgentRiskTier(context.Context, objectids.ProjectID, objectids.ApplicationID) (string, error) {
	return "", nil
}

type principalOf objectids.UserID

func (p principalOf) RunPrincipal(context.Context, *runtimev1.WorkerCommandV1) (workerdelegation.Principal, error) {
	return workerdelegation.Principal{UserID: objectids.UserID(p)}, nil
}

// admittedAt reads the escalation at a run's admission: the engine's
// reader, with the admission given (execution_jobs needs the whole
// admission chain, which is not this story).
type admittedAt struct {
	escalations *response.Escalations
	at          map[string]time.Time
}

func (a admittedAt) AnyEscalated(ctx context.Context, execution string) (bool, error) {
	return a.escalations.CoveredAt(ctx, a.at[execution])
}

func (a admittedAt) ApprovalEscalated(ctx context.Context, userID objectids.UserID, execution string) (bool, error) {
	return a.escalations.EscalatedAt(ctx, userID, a.at[execution])
}

func agentCommand(execution string) *runtimev1.WorkerCommandV1 {
	return &runtimev1.WorkerCommandV1{
		ExecutionId: execution, RootExecutionId: execution, ResourceProjectId: "7",
		CapabilityCommand: &runtimev1.WorkerCommandV1_AgentExecution{AgentExecution: &runtimev1.AgentExecutionCommandV1{}},
	}
}

func TestEscalationAppliesToRunsAdmittedWhileActive(t *testing.T) {
	f := newFixture(t)
	user := f.user("escalated@example.com")
	f.bind(`{"require_approval": {"duration_seconds": 900}}`)
	before := f.clock.Now().Add(-time.Minute)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	if res := f.pass(); res.Started != 1 {
		t.Fatalf("pass = %+v", res)
	}
	views := f.responses()
	if len(views) != 1 || views[0].Kind != response.KindRequireApproval || views[0].RequestsPerMin != 0 {
		t.Fatalf("responses = %+v", views)
	}
	if n := f.count(`SELECT count(*) FROM gateway.governance_config WHERE name = $1`, response.GovernanceName(views[0].ID)); n != 0 {
		t.Fatal("an approval escalation wrote a governance entry")
	}
	if f.restrictionSignals("approval_required") != 1 || f.restrictionAudits(response.AuditActionStarted) != 1 {
		t.Fatal("the escalation start has no signal or audit event")
	}
	during := f.clock.Now().Add(time.Minute)
	f.clock.Add(16 * time.Minute)
	if res := f.pass(); res.Ended != 1 {
		t.Fatalf("expiry sweep = %+v", res)
	}
	ended := f.responses()[0]
	if ended.EndedBy != response.EndedByExpiry || !ended.EndedAt.Equal(ended.ExpiresAt) {
		t.Fatalf("ended = %+v", ended)
	}
	if f.restrictionSignals("observed") != 1 || f.restrictionAudits(response.AuditActionEnded) != 1 {
		t.Fatal("the escalation end has no signal or audit event")
	}
	after := f.clock.Now()

	resolver, err := workerapprovalpolicy.NewResolver(unsavedSettings{}, noInputs{}, noTiers{})
	if err != nil {
		t.Fatal(err)
	}
	resolver.WithEscalations(admittedAt{
		escalations: response.NewEscalations(f.pool),
		at:          map[string]time.Time{"run-before": before, "run-during": during, "run-after": after},
	}, principalOf(user))
	escalated := []string{"write", "delete", "external_send", "payment", "code_execution"}
	for run, want := range map[string][]string{"run-before": nil, "run-during": escalated, "run-after": nil} {
		policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand(run))
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if policy != nil {
				t.Errorf("%s: policy %v, want none (the old policy of an unsaved section)", run, policy)
			}
			continue
		}
		if policy.GetRiskTier() != string(agentlifecycle.TierLow) || !slices.Equal(policy.GetApprovalCategories(), want) {
			t.Errorf("%s: policy %v, want %v", run, policy, want)
		}
	}
	// The run admitted during the escalation keeps its policy at a later
	// dispatch (after the end): the decision is the admission's.
	policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand("run-during"))
	if err != nil || policy == nil {
		t.Fatalf("a run in flight lost its policy: %v, %v", policy, err)
	}
	// Another person is never escalated.
	other, err := workerapprovalpolicy.NewResolver(unsavedSettings{}, noInputs{}, noTiers{})
	if err != nil {
		t.Fatal(err)
	}
	other.WithEscalations(admittedAt{escalations: response.NewEscalations(f.pool),
		at: map[string]time.Time{"run-during": during}}, principalOf(objectids.UserIDFromTestNumber(987651)))
	if p, err := other.WorkerApprovalPolicy(context.Background(), agentCommand("run-during")); err != nil || p != nil {
		t.Fatalf("another person: %v, %v", p, err)
	}
}

func TestEscalationReaderUsesTheRunsAdmission(t *testing.T) {
	f := newFixture(t)
	user := f.user("admission@example.com")
	f.bind(`{"require_approval": {}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.pass()
	escalations := response.NewEscalations(f.pool).WithClock(f.clock.Now)
	// A run with no admission row is one being admitted now: escalated
	// while the response is active.
	got, err := escalations.ApprovalEscalated(context.Background(), user, "exec-not-admitted-yet")
	if err != nil || !got {
		t.Fatalf("a run admitted now: %v, %v; want escalated", got, err)
	}
	if got, err := escalations.ApprovalEscalated(context.Background(), objectids.UserIDFromTestNumber(987651), "exec-not-admitted-yet"); err != nil || got {
		t.Fatalf("another person: %v, %v", got, err)
	}
	if got, err := escalations.EscalatedAt(context.Background(), user, f.clock.Now().Add(-time.Hour)); err != nil || got {
		t.Fatalf("before the start: %v, %v", got, err)
	}
	// The dispatch's cheap check: covered now, not before the start.
	if got, err := escalations.AnyEscalated(context.Background(), "exec-not-admitted-yet"); err != nil || !got {
		t.Fatalf("any escalation now: %v, %v; want covered", got, err)
	}
	if got, err := escalations.CoveredAt(context.Background(), f.clock.Now().Add(-time.Hour)); err != nil || got {
		t.Fatalf("any escalation before the start: %v, %v", got, err)
	}
}
