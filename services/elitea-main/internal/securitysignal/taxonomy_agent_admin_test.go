package securitysignal

// The five types of agentic administration (ADR-0064 F.4, issue 3807),
// taxonomy 1.22.0: their severities, dispositions and coalescing, the floor
// type, and the change kind agentic_admin_widened.

import (
	"slices"
	"testing"
)

func TestAgentAdminTypesHaveTheADRSeveritiesDispositionsAndCoalescing(t *testing.T) {
	reg := Builtin()
	authorized, ok := reg.Lookup(TypeAgentAdminClientAuthorized)
	if !ok || !authorized.NoCoalesce || !slices.Equal(authorized.Dispositions, []Disposition{observed}) {
		t.Fatalf("client_authorized: %+v", authorized)
	}
	for scope, want := range map[string]Severity{ScopeClassRead: SeverityMedium, ScopeClassWrite: SeverityHigh, ScopeClassPersonalData: SeverityHigh} {
		if got, err := authorized.DefaultSeverity(observed, scope); err != nil || got != want {
			t.Errorf("client_authorized scope_class %s: %s, %v; want %s", scope, got, err, want)
		}
	}
	if _, err := authorized.DefaultSeverity(observed, "admin"); err == nil {
		t.Error("an unknown scope_class has a severity")
	}

	refused, ok := reg.Lookup(TypeAgentAdminRefused)
	if !ok || refused.NoCoalesce || !slices.Equal(refused.Dispositions, []Disposition{blocked}) || refused.Attribute == nil || refused.Attribute.Name != "reason" {
		t.Fatalf("refused: %+v", refused)
	}
	for _, reason := range []string{"missing_scope", "typed_name_mismatch", "elevation_active", "stale_sign_in"} {
		if got, err := refused.DefaultSeverity(blocked, reason); err != nil || got != SeverityInfo {
			t.Errorf("refused reason %s: %s, %v; want info", reason, got, err)
		}
	}

	applied, ok := reg.Lookup(TypeAgentAdminCriticalApplied)
	if !ok || !applied.NoCoalesce || !slices.Equal(applied.Dispositions, []Disposition{observed}) {
		t.Fatalf("critical_applied: %+v", applied)
	}
	if got, err := applied.DefaultSeverity(observed, ""); err != nil || got != SeverityHigh {
		t.Errorf("critical_applied: %s, %v; want high", got, err)
	}

	declined, ok := reg.Lookup(TypeAgentAdminConfirmationDeclined)
	if !ok || declined.NoCoalesce || !slices.Equal(declined.Dispositions, []Disposition{blocked}) {
		t.Fatalf("confirmation_declined: %+v", declined)
	}
	if got, err := declined.DefaultSeverity(blocked, ""); err != nil || got != SeverityInfo {
		t.Errorf("confirmation_declined: %s, %v; want info", got, err)
	}

	burst, ok := reg.Lookup(TypeAgentAdminRefusalBurst)
	if !ok || burst.Category() != DerivedCategory || !burst.NoCoalesce {
		t.Fatalf("refusal_burst: %+v", burst)
	}
	if got, err := burst.DefaultSeverity(observed, ""); err != nil || got != SeverityMedium {
		t.Errorf("refusal_burst: %s, %v; want medium", got, err)
	}
}

// access.agent_admin_critical_applied is a floor type, as the
// access.break_glass_* types are; the other four are not.
func TestOnlyTheCriticalApplyOfAgentAdministrationIsAFloorType(t *testing.T) {
	if !IsFloorType("access.agent_admin_critical_applied") || !IsFloor("access.agent_admin_critical_applied") {
		t.Fatal("access.agent_admin_critical_applied is not a floor type")
	}
	for _, name := range []string{TypeAgentAdminClientAuthorized, TypeAgentAdminRefused, TypeAgentAdminConfirmationDeclined, TypeAgentAdminRefusalBurst} {
		if IsFloorType(name) {
			t.Errorf("%s is a floor type", name)
		}
	}
}

func TestTheAgenticAdminWidenedKindIsInTheCatalogAndRaised(t *testing.T) {
	if ChangeAgenticAdminWidened != "agentic_admin_widened" || !IsWeakeningKind(ChangeAgenticAdminWidened) {
		t.Fatalf("kind %q, in catalog %v", ChangeAgenticAdminWidened, IsWeakeningKind(ChangeAgenticAdminWidened))
	}
	for _, k := range WeakeningKinds() {
		if k.Kind == ChangeAgenticAdminWidened {
			// F.5 (#3809) raises it (signalconfig), so it names no WiredBy.
			if k.WiredBy != "" || k.Administration {
				t.Fatalf("catalog entry %+v: want a raised kind that is not an administration kind", k)
			}
			return
		}
	}
	t.Fatal("the catalog does not list the kind")
}
