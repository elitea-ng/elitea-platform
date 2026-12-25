package securitysignal

import (
	"errors"
	"fmt"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationnotice"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func deniedCredentialEvent() securityaudit.SecurityEvent {
	return securityaudit.SecurityEvent{
		ID: "0190a8d2-0000-7000-8000-000000002366", Type: securityaudit.TypeDecision, Time: time.Unix(1_800_000_000, 0).UTC(),
		GUIDChain: true, ProjectGUID: testProjectGUID(42), Action: CredentialUseAction, Effect: securityaudit.EffectDeny, Reasons: []string{"grant_missing"},
		PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", ExecutionID: "execution-1", DecisionID: "0190a8d2-0000-7000-8000-00000000d001",
		CorrelationID: "4bf92f3577b34da6a3ce929d0e0e4736",
	}
}

// requireIngestible checks the derived input passes the ingest grammar
// whole: a producer never emits a field the grammar drops.
func requireIngestible(t *testing.T, in Input) {
	t.Helper()
	if _, drops := sanitize(in); len(drops) != 0 {
		t.Fatalf("the grammar drops %+v of %+v", drops, in)
	}
}

func TestCredentialDeniedSignalIsDerivedOnlyFromCredentialDenies(t *testing.T) {
	deny := deniedCredentialEvent()
	in, ok := DeriveCredentialDeniedSignal(deny)
	if !ok || !observes(deny) {
		t.Fatal("a credential deny gave no signal")
	}
	if in.Type != TypeCredentialDenied || in.Disposition != DispositionRejected || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(42)) ||
		in.Actor.Type != "user" || in.Actor.UserID != objectids.UserIDFromTestNumber(7) || in.ExecutionID != "execution-1" || in.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		in.API != CredentialUseAction || in.SourceService != "elitea-worker" {
		t.Fatalf("input %+v", in)
	}
	want := []string{LabelAuditEvent + deny.ID, LabelDecision + deny.DecisionID, LabelReason + "grant_missing"}
	if fmt.Sprint(in.Labels) != fmt.Sprint(want) {
		t.Fatalf("labels %v, want %v", in.Labels, want)
	}
	if in.EventID == deny.ID {
		t.Fatal("the signal reuses its source's id")
	}
	if again, _ := DeriveCredentialDeniedSignal(deny); again.EventID != in.EventID {
		t.Fatal("the same event gave another signal id")
	}
	requireIngestible(t, in)
	other := deny
	other.CorrelationID = "request-1"
	if o, _ := DeriveCredentialDeniedSignal(other); o.TraceID != "" {
		t.Fatalf("a correlation id that is no trace id was passed: %q", o.TraceID)
	}

	session := deny
	session.Type, session.Action, session.PrincipalRef = securityaudit.TypeAgentSession, "agent_session.open", "system:agent-identity-broker"
	// The agent.session event does not record who asked: no src_endpoint.
	if s, ok := DeriveCredentialDeniedSignal(session); !ok || s.Actor.Type != "unknown" || !observes(session) ||
		s.SourceService != "" || s.API != "agent_session.open" {
		t.Fatalf("agent.session deny: %+v %v", s, ok)
	}

	for name, e := range map[string]securityaudit.SecurityEvent{
		"allow":             func() securityaudit.SecurityEvent { e := deny; e.Effect = securityaudit.EffectAllow; return e }(),
		"lifecycle deny":    func() securityaudit.SecurityEvent { e := deny; e.Action = "agent.lifecycle.transition"; return e }(),
		"session allow":     func() securityaudit.SecurityEvent { e := session; e.Effect = securityaudit.EffectAllow; return e }(),
		"credential.redeem": func() securityaudit.SecurityEvent { e := deny; e.Type = securityaudit.TypeCredentialRedeem; return e }(),
	} {
		if _, ok := DeriveCredentialDeniedSignal(e); ok {
			t.Errorf("%s gave a signal", name)
		}
		if e.Type == securityaudit.TypeDecision || e.Type == securityaudit.TypeAgentSession {
			if observes(e) {
				t.Errorf("%s is observed", name)
			}
		}
	}
}

// The ingest keeps 16 labels: the audit event and the decision, then the
// first 14 reasons (15 without a decision id). The named event holds them all.
func TestCredentialDeniedSignalBoundsItsReasons(t *testing.T) {
	deny := deniedCredentialEvent()
	deny.Reasons = nil
	for n := range 20 {
		deny.Reasons = append(deny.Reasons, fmt.Sprintf("reason_%02d", n))
	}
	in, _ := DeriveCredentialDeniedSignal(deny)
	if len(in.Labels) != maxLabels || in.Labels[maxLabels-1] != LabelReason+"reason_13" {
		t.Fatalf("labels %v", in.Labels)
	}
	requireIngestible(t, in)
	// Without a decision id (an agent.session deny) 15 reasons fit.
	deny.DecisionID = ""
	in, _ = DeriveCredentialDeniedSignal(deny)
	if len(in.Labels) != maxLabels || in.Labels[1] != LabelReason+"reason_00" || in.Labels[maxLabels-1] != LabelReason+"reason_14" {
		t.Fatalf("labels without a decision %v", in.Labels)
	}
	requireIngestible(t, in)
}

func TestUserActorIsOnlyAPerson(t *testing.T) {
	for principal, want := range map[string]string{
		"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007": "user", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000": "unknown", "user:x": "unknown", "agent:7": "unknown", "": "unknown", "7": "unknown",
	} {
		if got := userActorOf(principal).Type; got != want {
			t.Errorf("%q: %s, want %s", principal, got, want)
		}
	}
}

func refusedNotice() delegationnotice.Refusal {
	return delegationnotice.Refusal{
		Notice: delegationnotice.Notice{ID: "call-1", Kind: "refused", Reason: "no_grant", Code: "DELEGATION_GRANT_MISSING",
			Edge: delegationnotice.Edge{Kind: "agent_tool", CallerID: objectids.ApplicationIDFromTestNumber(uint64(2)), CalleeID: objectids.ApplicationIDFromTestNumber(uint64(1))}},
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(1)), ExecutionID: "execution-1", At: time.Unix(1_800_000_000, 0).UTC(),
	}
}

func TestDelegationRefusedSignal(t *testing.T) {
	r := refusedNotice()
	in, ok := DeriveDelegationRefusedSignal(r)
	if !ok || in.Type != TypeDelegationRefused || in.Actor.Type != "agent" || in.Actor.ID != objectids.ApplicationIDFromTestNumber(2).String() ||
		in.API != "delegation.agent_tool" || in.SourceService != "elitea-worker" || in.ExecutionID != "execution-1" {
		t.Fatalf("input %+v", in)
	}
	requireIngestible(t, in)
	if again, _ := DeriveDelegationRefusedSignal(r); again.EventID != in.EventID {
		t.Fatal("a replayed notice gave another signal id")
	}
	other := r
	other.ExecutionID = "execution-2"
	if o, _ := DeriveDelegationRefusedSignal(other); o.EventID == in.EventID {
		t.Fatal("the same tool call id in another run gave the same signal id")
	}
	noCaller := r
	noCaller.Notice.Edge.CallerID = objectids.ApplicationIDFromTestNumber(uint64(0))
	if n, _ := DeriveDelegationRefusedSignal(noCaller); n.Actor.Type != "unknown" {
		t.Fatalf("actor %+v", n.Actor)
	}
	narrowed := r
	narrowed.Notice.Kind, narrowed.Notice.Reason = "narrowed", "stale"
	if _, ok := DeriveDelegationRefusedSignal(narrowed); ok {
		t.Fatal("a narrowed notice gave a signal")
	}
}

// Every refused assertion takes the pre-authentication budget, with or
// without a signed-in person: the assertion is unverified, so refused ones
// cannot crowd the authenticated budget.
func TestRemoteAgentRefusalSignalTakesThePreAuthBudget(t *testing.T) {
	b, _ := newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{})
	signals := RemoteAgentRefusalSignals{Buffer: b}
	r := RemoteAgentRefusal{AuditEventID: "0190a8d2-0000-7000-8000-00000000a001", RefusalID: "0190a8d2-0000-7000-8000-00000000a001",
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(9)), UserID: objectids.UserIDFromTestNumber(42), Code: "agent_assertion_replayed", Operation: "mcp.endpoint",
		TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
	signals.RemoteAgentRefused(r)
	pre := r
	pre.UserID, pre.AuditEventID, pre.TraceID = objectids.UserID{}, "", "not-a-trace"
	signals.RemoteAgentRefused(pre)
	if b.Len(BudgetAuthenticated) != 0 || b.Len(BudgetPreAuth) != 2 {
		t.Fatalf("authenticated %d, pre-auth %d", b.Len(BudgetAuthenticated), b.Len(BudgetPreAuth))
	}
	in, ok := DeriveRemoteAgentRefusalSignal(r)
	if !ok || in.Actor.Type != "user" || in.Actor.UserID != objectids.UserIDFromTestNumber(42) || in.API != "mcp.endpoint" || in.SourceService != "" ||
		in.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("input %+v", in)
	}
	requireIngestible(t, in)
	if p, _ := DeriveRemoteAgentRefusalSignal(pre); p.Actor.Type != "unknown" || len(p.Labels) != 1 || p.TraceID != "" {
		t.Fatalf("pre-auth input %+v", p)
	}
	if _, ok := DeriveRemoteAgentRefusalSignal(RemoteAgentRefusal{Code: "x"}); ok {
		t.Fatal("a refusal without an id gave a signal")
	}
	(RemoteAgentRefusalSignals{}).RemoteAgentRefused(r) // no buffer: nothing, no panic
}

// A refused or failed derived signal: only a failure is a drop.
func TestDerivedFailureCountsOnlyIngestErrors(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	i := &Ingester{dropped: newDroppedCounter(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))}
	i.countDerivedFailure(fmt.Errorf("refused: %w", ErrRejected))
	i.countDerivedFailure(nil)
	i.countDerivedFailure(errors.New("database down"))
	if got := droppedCounts(t, reader)[DropIngestError]; got != 1 {
		t.Fatalf("ingest_error %d, want 1", got)
	}
}
