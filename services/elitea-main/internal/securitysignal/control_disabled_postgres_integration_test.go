package securitysignal

// platform.control_disabled from a config.changed event marked with a
// detection-weakening change (issue 2636) against a real PostgreSQL: one
// signal per change kind, in the append's transaction, never coalesced, and
// no signal for an unmarked config.changed. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func guardrailConfigChange(changes ...string) securityaudit.SecurityEvent {
	e := securityaudit.SecurityEvent{
		Type: securityaudit.TypeConfigChanged, Action: "config.guardrail.updated", Effect: securityaudit.EffectAllow,
		PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", ResourceType: "guardrail", ResourceID: uuid.NewString(),
		Reasons: []string{"field:enabled", "type:guardrail"},
	}
	securityaudit.MarkControlDisabled(&e, changes...)
	return e
}

func TestMarkedConfigChangeRaisesOneSignalPerChangeKind(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))

	// An unmarked config.changed raises nothing.
	appendEvent(t, pool, guardrailConfigChange())
	if got := signalsOf(t, pool, TypeControlDisabled); len(got) != 0 {
		t.Fatalf("an unmarked config.changed raised %+v", got)
	}

	e := guardrailConfigChange(ChangeGuardrailRowDisabled, ChangeFailModeOpen)
	id := appendEvent(t, pool, e)
	got := signalsOf(t, pool, TypeControlDisabled)
	if len(got) != 2 {
		t.Fatalf("%d signals, want one per change kind", len(got))
	}
	for i, change := range []string{ChangeGuardrailRowDisabled, ChangeFailModeOpen} {
		s := got[i]
		if s.Severity != SeverityHigh || !hasLabel(s, LabelChange+change) || !hasLabel(s, LabelAuditEvent+id) ||
			!hasLabel(s, LabelResource+"guardrail:"+e.ResourceID) {
			t.Fatalf("signal %d = %+v, want a high %s naming the audit event and the row", i, s, change)
		}
	}
}

// Two detection-weakening changes by one administrator inside one window are
// two ledger rows (NoCoalesce): a second guardrail row, and a critical
// break_glass_approval_off after a high guardrail_row_disabled.
func TestControlDisabledNeverCoalesces(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(breakGlassDay.Add(9 * time.Hour))
	installClockedProducer(t, clock)

	appendEvent(t, pool, guardrailConfigChange(ChangeGuardrailRowDisabled))
	clock.Set(breakGlassDay.Add(9*time.Hour + 10*time.Second))
	appendEvent(t, pool, guardrailConfigChange(ChangeGuardrailRowDisabled))
	clock.Set(breakGlassDay.Add(9*time.Hour + 20*time.Second))
	appendAccessChange(t, pool, securityaudit.AdminAccessChanged{
		ActorUserID: objectids.UserIDFromTestNumber(7), SubjectType: "configuration_section", SubjectID: "break_glass",
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessBreakGlassApproval, Fields: []string{"approval_required"},
			Before: []string{"approval_required"}, ReasonCode: ReasonApprovalOffRequested,
		},
	})
	got := signalsOf(t, pool, TypeControlDisabled)
	if len(got) != 3 {
		t.Fatalf("%d rows for three changes by one administrator in 20 s, want 3", len(got))
	}
	if got[0].Severity != SeverityHigh || got[1].Severity != SeverityHigh || got[2].Severity != SeverityCritical ||
		!hasLabel(got[2], LabelChange+ChangeBreakGlassApprovalOff) {
		t.Fatalf("rows %+v, want high, high, critical", got)
	}
	if counts := windowCounts(t, pool, TypeControlDisabled); len(counts) != 0 {
		t.Fatalf("a control_disabled opened coalescing windows: %v", counts)
	}
}
