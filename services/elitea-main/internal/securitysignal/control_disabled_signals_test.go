package securitysignal

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The observer's filter runs before any savepoint: a config.changed event
// with no control_disabled mark is not observed, so it opens no savepoint.
func TestObserverFilterSkipsUnmarkedConfigChanges(t *testing.T) {
	plain := securityaudit.SecurityEvent{Type: securityaudit.TypeConfigChanged, Action: "config.platform_preamble.revised",
		Reasons: []string{"revision:3"}}
	if observes(plain) {
		t.Fatal("an unmarked config.changed is observed (it would open a savepoint)")
	}
	marked := plain
	securityaudit.MarkControlDisabled(&marked, ChangeGuardrailRowDisabled)
	if !observes(marked) {
		t.Fatal("a marked config.changed is not observed")
	}
	// The mark means nothing on another type.
	other := securityaudit.SecurityEvent{Type: securityaudit.TypeGrantChanged, Reasons: marked.Reasons}
	if len(DeriveControlDisabledSignals(other)) != 0 {
		t.Fatal("a grant.changed with the reason derived a control_disabled")
	}
}

func TestDeriveControlDisabledSignals(t *testing.T) {
	e := securityaudit.SecurityEvent{
		ID: "0190d3c4-0000-7000-8000-000000000001", Type: securityaudit.TypeConfigChanged, Action: "config.guardrail.deleted",
		PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000009", ResourceType: "guardrail", ResourceID: "6f1c9a52-3d0e-4b7a-9c41-2b8e0d7f5a10",
	}
	securityaudit.MarkControlDisabled(&e, ChangeGuardrailRowDisabled, ChangeGuardrailRowDisabled, ChangeFailModeOpen)
	got := DeriveControlDisabledSignals(e)
	if len(got) != 2 {
		t.Fatalf("%d signals, want one per distinct change kind", len(got))
	}
	if got[0].EventID == got[1].EventID {
		t.Fatal("two change kinds share an event id")
	}
	for i, change := range []string{ChangeGuardrailRowDisabled, ChangeFailModeOpen} {
		in := got[i]
		if in.Type != TypeControlDisabled || in.AttributeValue != change || in.Actor.UserID != objectids.UserIDFromTestNumber(9) ||
			in.Disposition != DispositionObserved {
			t.Fatalf("signal %d = %+v", i, in)
		}
		sev, err := Builtin().DefaultSeverity(in.Type, in.Disposition, in.AttributeValue)
		if err != nil || sev != SeverityHigh {
			t.Fatalf("%s severity %q %v, want high", change, sev, err)
		}
	}
	// A redelivered event gives the same ids.
	if again := DeriveControlDisabledSignals(e); again[0].EventID != got[0].EventID {
		t.Fatal("event ids are not stable")
	}
}
