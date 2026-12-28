package securitysignal

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const planted = "nc-plant-3e1f<&>"

func rejectedEvent(path string) securityaudit.SecurityEvent {
	return securityaudit.SecurityEvent{
		ID: "0190a6c8-0000-7000-8000-000000002377", Type: securityaudit.TypeAgentApproval,
		GUIDChain: true, ProjectGUID: testProjectGUID(4), Action: ApprovalRejectedAction,
		Reasons:      []string{"path:" + path, "origin:schedule", "guardrail:sensitive_tool", "action:reject", planted},
		PrincipalRef: "user:00000000-0000-0000-0000-000000000042", ExecutionID: "exec-1", InvocationID: planted, ResourceID: planted,
		ToolName: "delete_rows", ToolkitName: "crm", ArgumentsDigest: "sha256:" + strings.Repeat("0f", 32),
	}
}

func TestApprovalRejectedSignal(t *testing.T) {
	in, ok := DeriveApprovalRejectedSignal(rejectedEvent("root"))
	if !ok {
		t.Fatal("no signal")
	}
	if in.Type != TypeApprovalRejected || in.Disposition != DispositionRejected || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(4)) ||
		in.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(42), Role: "subject"}) || in.ExecutionID != "exec-1" || in.Origin != OriginServer {
		t.Fatalf("signal = %+v", in)
	}
	want := []string{"path:root", "trigger_origin:schedule", "guardrail:sensitive_tool", "tool:delete_rows", "toolkit:crm"}
	if !slices.Equal(in.Labels, want) {
		t.Fatalf("labels = %v, want %v", in.Labels, want)
	}
	if in.Evidence == nil || in.Evidence.Digest != "sha256:"+strings.Repeat("0f", 32) {
		t.Fatalf("evidence = %+v", in.Evidence)
	}
	assertNoPlanted(t, in)
	// The same event gives the same id (a redelivered append stores once).
	again, _ := DeriveApprovalRejectedSignal(rejectedEvent("root"))
	if again.EventID != in.EventID || in.EventID == rejectedEvent("root").ID {
		t.Fatalf("event ids %s / %s", in.EventID, again.EventID)
	}
	// A desktop rejection gives a signal only from a commit at the signal
	// contract (E9.8b), and then with origin client.
	deskEvent := rejectedEvent("desktop")
	deskEvent.Reasons = append(deskEvent.Reasons, ApprovalSignalContractReason+"1")
	desk, ok := DeriveApprovalRejectedSignal(deskEvent)
	if !ok || desk.Origin != OriginClient {
		t.Fatalf("desktop at the contract = %+v, %t; want origin client", desk, ok)
	}
	for _, reasons := range [][]string{nil, {ApprovalSignalContractReason + "0"}, {ApprovalSignalContractReason + "x"}} {
		old := rejectedEvent("desktop")
		old.Reasons = append(old.Reasons, reasons...)
		if in, ok := DeriveApprovalRejectedSignal(old); ok {
			t.Fatalf("a desktop rejection with reasons %v gave %+v; want none below the contract", reasons, in)
		}
	}
	system := rejectedEvent("root")
	system.PrincipalRef = "system:elitea-main"
	if _, ok := DeriveApprovalRejectedSignal(system); ok {
		t.Fatal("a rejection with no person gave a signal")
	}
	approved := rejectedEvent("root")
	approved.Action = "agent.approval.approved"
	if observesRuntimeSafety(approved) || len(DeriveRuntimeSafetySignals(approved)) != 0 {
		t.Fatal("an approved decision is observed")
	}
}

func TestCapReachedSignal(t *testing.T) {
	stop := safety.CapStop{Source: safety.CapStopSpendCap, ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), ExecutionID: "exec-2", Generation: 1, Cap: "max_spend"}
	in, ok := DeriveCapReachedSignal(stop)
	if !ok || in.Type != TypeCapReached || in.Disposition != DispositionBlocked || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(3)) || in.ExecutionID != "exec-2" ||
		!slices.Equal(in.Labels, []string{"cap:max_spend", "stop:spend_cap"}) {
		t.Fatalf("signal = %+v, %t", in, ok)
	}
	again, _ := DeriveCapReachedSignal(stop)
	if again.EventID != in.EventID {
		t.Fatal("a second pass over the same stop has another event id")
	}
	if _, ok := DeriveCapReachedSignal(safety.CapStop{Source: "other", ExecutionID: "e", Cap: "max_spend"}); ok {
		t.Fatal("an unknown stop source gave a signal")
	}
}

func TestSuspensionSignal(t *testing.T) {
	agent := safety.Suspension{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](5), Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(uint64(2)), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(9))},
		Reason: planted, Source: safety.SourceBreaker, ResumeRequires: safety.ResumeTwoPerson,
		Detail: map[string]any{"tool_name": planted},
	}
	start, ok := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionStart, Suspension: agent})
	if !ok || start.Disposition != DispositionSuspended || start.ProjectID != objectids.ProjectIDFromTestNumber(uint64(2)) || start.Target == nil || start.Target.ID != objectids.ApplicationIDFromTestNumber(9).String() ||
		start.Actor.Type != "system" || start.AttributeValue != "breaker" {
		t.Fatalf("start = %+v", start)
	}
	if !slices.Equal(start.Labels, []string{"phase:start", "scope:agent", "source:breaker", "resume_requires:two_person"}) {
		t.Fatalf("labels = %v", start.Labels)
	}
	assertNoPlanted(t, start)
	end, _ := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionEnd, Suspension: agent, ActorID: objectids.UserIDFromTestNumber(8)})
	if end.Disposition != DispositionObserved || end.Actor.UserID != objectids.UserIDFromTestNumber(8) || end.EventID == start.EventID {
		t.Fatalf("end = %+v", end)
	}
	toolkit := safety.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](6), Target: safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "github"}, Source: safety.SourceManual}
	if in, _ := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionStart, Suspension: toolkit, ActorID: objectids.UserIDFromTestNumber(7)}); in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || in.Target != nil || in.Actor.UserID != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("toolkit scope = %+v", in)
	}
}

// Only the synthetic agent's self-test suspension is rated as the
// self-test; a row that claims the source on another target is rated as a
// manual one (high).
func TestSelfTestRatingOnlyForTheSyntheticAgent(t *testing.T) {
	synthetic := safety.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](1), Target: safety.Target{Scope: safety.ScopeAgent}, Source: safety.SourceSelfTest}
	if in, _ := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionStart, Suspension: synthetic}); in.AttributeValue != SuspensionSourceSelfTest {
		t.Fatalf("synthetic = %q", in.AttributeValue)
	}
	claimed := safety.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](2), Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(4))}, Source: safety.SourceSelfTest}
	if in, _ := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionStart, Suspension: claimed}); in.AttributeValue != SuspensionSourceManual {
		t.Fatalf("claimed = %q", in.AttributeValue)
	}
	reg := Builtin()
	for source, want := range map[string]Severity{
		SuspensionSourceSelfTest: SeverityInfo, SuspensionSourceManual: SeverityHigh, SuspensionSourceBreaker: SeverityHigh,
		SuspensionSourceCertification: SeverityHigh, SuspensionSourceDismissal: SeverityHigh,
	} {
		if got, err := reg.DefaultSeverity(TypeSuspended, DispositionSuspended, source); err != nil || got != want {
			t.Errorf("start %s = %s, want %s", source, got, want)
		}
		if got, err := reg.DefaultSeverity(TypeSuspended, DispositionObserved, source); err != nil || got != SeverityInfo {
			t.Errorf("end %s = %s, want info", source, got)
		}
	}
}

// A source outside the closed set is never a value the registry cannot
// rate: the producer rates it as manual, and the registry refuses an
// unknown value with an error (the ledger's "attribute" refusal), never a
// panic.
func TestSuspensionSourceOutsideTheClosedSet(t *testing.T) {
	unknown := safety.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), Target: safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(uint64(2))}, Source: "other"}
	in, ok := DeriveSuspensionSignal(safety.SuspensionChange{Phase: safety.SuspensionStart, Suspension: unknown})
	if !ok || in.AttributeValue != SuspensionSourceManual {
		t.Fatalf("unknown source = %q, %t", in.AttributeValue, ok)
	}
	if sev, err := Builtin().DefaultSeverity(TypeSuspended, DispositionSuspended, in.AttributeValue); err != nil || sev != SeverityHigh {
		t.Fatalf("severity = %s, %v", sev, err)
	}
	for _, d := range []Disposition{DispositionSuspended, DispositionObserved} {
		if _, err := Builtin().DefaultSeverity(TypeSuspended, d, "other"); !errors.Is(err, ErrUnknownValue) {
			t.Fatalf("%s: an unknown source = %v, want ErrUnknownValue", d, err)
		}
	}
}

func TestSelfTestFailedSignal(t *testing.T) {
	in, ok := DeriveSelfTestFailedSignal(SelfTestFailure{SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](3), Reason: safety.SelfTestFailureLeftActive})
	if !ok || in.Type != TypeSelfTestFailed || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || !slices.Contains(in.Labels, "reason:left_active") {
		t.Fatalf("signal = %+v", in)
	}
	if sev, err := Builtin().DefaultSeverity(TypeSelfTestFailed, DispositionObserved, ""); err != nil || sev != SeverityHigh {
		t.Fatalf("severity = %s", sev)
	}
	if _, ok := DeriveSelfTestFailedSignal(SelfTestFailure{Reason: planted}); ok {
		t.Fatal("an unknown failure gave a signal")
	}
}

func TestBreakerNumbers(t *testing.T) {
	for raw, want := range map[string]string{"5": "5", "62.5": "62.50", "12.346": "12.35", "x": "", "NaN": ""} {
		if got := breakerNumber(raw); got != want {
			t.Errorf("%s = %q, want %q", raw, got, want)
		}
	}
}

func assertNoPlanted(t *testing.T, in Input) {
	t.Helper()
	fields := append([]string{in.ExecutionID, in.API, in.AttributeValue}, in.Labels...)
	if in.Target != nil {
		fields = append(fields, in.Target.ID)
	}
	if in.Evidence != nil {
		fields = append(fields, in.Evidence.Digest, in.Evidence.Ref)
	}
	for _, f := range fields {
		if strings.Contains(f, "nc-plant") {
			t.Fatalf("planted text in %q", f)
		}
	}
}
