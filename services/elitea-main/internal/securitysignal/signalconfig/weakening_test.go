package signalconfig

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func anyList(values ...string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

func TestSectionWeakeningOneKindPerChangeAndNoneTheOtherWay(t *testing.T) {
	reg := securitysignal.Builtin()
	all := SignalCategories(reg)
	noContent := slices.DeleteFunc(slices.Clone(all), func(c string) bool { return c == "content" })
	for _, c := range []struct {
		name  string
		prior platformconfig.Values
		saved map[string]any
		want  []string
	}{
		{"category off", nil, map[string]any{KeySecuritySignalsEnabledCategories: anyList(noContent...)}, []string{securitysignal.ChangeCategoryDisabled}},
		{"category on", platformconfig.Values{KeySecuritySignalsEnabledCategories: anyList(noContent...)},
			map[string]any{KeySecuritySignalsEnabledCategories: anyList(all...)}, nil},
		{"severity lowered", nil, map[string]any{KeySecuritySignalsSeverityOverrides: anyList("content.secret=medium")}, []string{securitysignal.ChangeSeverityLowered}},
		{"one row lowered", nil, map[string]any{KeySecuritySignalsSeverityOverrides: anyList("content.exfil_url:blocked=medium")}, []string{securitysignal.ChangeSeverityLowered}},
		{"raised override removed", platformconfig.Values{KeySecuritySignalsSeverityOverrides: anyList("access.authz_denied=high")},
			map[string]any{KeySecuritySignalsSeverityOverrides: anyList()}, []string{securitysignal.ChangeSeverityLowered}},
		{"severity raised", nil, map[string]any{KeySecuritySignalsSeverityOverrides: anyList("access.authz_denied=high")}, nil},
		{"window widened", nil, map[string]any{KeySecuritySignalsCoalescingWindow: float64(600)}, []string{securitysignal.ChangeCoalescingWidened}},
		{"window narrowed", nil, map[string]any{KeySecuritySignalsCoalescingWindow: float64(30)}, nil},
		{"unrelated key", nil, map[string]any{KeySecuritySignalsContentLevelCeiling: ContentLevelReference}, nil},
		{"all three", nil, map[string]any{
			KeySecuritySignalsEnabledCategories: anyList(noContent...),
			KeySecuritySignalsSeverityOverrides: anyList("content.secret=low"),
			KeySecuritySignalsCoalescingWindow:  float64(3600),
		}, []string{securitysignal.ChangeCategoryDisabled, securitysignal.ChangeSeverityLowered, securitysignal.ChangeCoalescingWidened}},
	} {
		if got := SectionWeakening(reg, c.prior, c.saved); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// AC: lowering the severity of platform.control_disabled, or of any floor
// type, below its registry default is refused by the section validator;
// raising it is accepted.
func TestSectionValidatorRefusesEveryFloorTypeBelowItsDefault(t *testing.T) {
	reg := securitysignal.Builtin()
	floors := securitysignal.FloorTypes(reg)
	if !slices.Contains(floors, securitysignal.TypeControlDisabled) {
		t.Fatalf("platform.control_disabled is not a floor type: %q", floors)
	}
	for _, typ := range floors {
		tt, _ := reg.Lookup(typ)
		for _, row := range tt.Severity {
			for _, sev := range severities {
				entry := SeverityOverride{Type: typ, RowKey: severityRowKey(row), Severity: sev}.String()
				reason := ValidateSecuritySignalsValues(reg, map[string]any{KeySecuritySignalsSeverityOverrides: anyList(entry)})
				if refused := reason != ""; refused != (sev.Rank() < row.Severity.Rank()) {
					t.Errorf("%s: refused %v (%s), default %s", entry, refused, reason, row.Severity)
				}
			}
		}
	}
	// The category route: platform cannot be switched off.
	if reason := ValidateSecuritySignalsValues(reg, map[string]any{KeySecuritySignalsEnabledCategories: anyList("content")}); reason == "" {
		t.Error("a save without the platform category was accepted")
	}
}
