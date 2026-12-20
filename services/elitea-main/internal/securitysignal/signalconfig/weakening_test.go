package signalconfig

import (
	"encoding/json"
	"os"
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

// ADR-0064 F.4: the critical apply of agentic administration is a floor
// type of the access category, and a platform override cannot lower it.
func TestACriticalAgentAdministrationApplyCannotBeLowered(t *testing.T) {
	reg := securitysignal.Builtin()
	if !slices.Contains(securitysignal.FloorTypes(reg), securitysignal.TypeAgentAdminCriticalApplied) {
		t.Fatal("access.agent_admin_critical_applied is not a floor type")
	}
	for _, sev := range []securitysignal.Severity{securitysignal.SeverityMedium, securitysignal.SeverityInfo} {
		entry := SeverityOverride{Type: securitysignal.TypeAgentAdminCriticalApplied, Severity: sev}.String()
		if reason := ValidateSecuritySignalsValues(reg, map[string]any{KeySecuritySignalsSeverityOverrides: anyList(entry)}); reason == "" {
			t.Errorf("%s was accepted: a platform override lowered a floor type", entry)
		}
	}
	raise := SeverityOverride{Type: securitysignal.TypeAgentAdminCriticalApplied, Severity: securitysignal.SeverityCritical}.String()
	if reason := ValidateSecuritySignalsValues(reg, map[string]any{KeySecuritySignalsSeverityOverrides: anyList(raise)}); reason != "" {
		t.Errorf("raising it was refused: %s", reason)
	}
}

// The switchable categories are the taxonomy's categories (the published
// listing), whether or not a type of each is registered in code yet.
func TestSwitchableCategoriesAreTheTaxonomyCategories(t *testing.T) {
	raw, err := os.ReadFile("../../../../../libs/jsonschema/audit/v1/signal-taxonomy.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Types []struct {
			Category string `json:"category"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var cats []string
	for _, ty := range doc.Types {
		if !slices.Contains(cats, ty.Category) {
			cats = append(cats, ty.Category)
		}
	}
	slices.Sort(cats)
	if !slices.Equal(cats, securitysignal.SwitchableCategories) {
		t.Fatalf("taxonomy categories %q, SwitchableCategories %q: a new category stays on until the section stores which categories a save saw (see SwitchableCategories)", cats, securitysignal.SwitchableCategories)
	}
}

// A saved allow-list switches off only the switchable categories it omits:
// a category a later taxonomy adds is never dropped by an older save, and a
// section never saved switches nothing off.
func TestRecordingSettingsSwitchOffOnlyWhatASaveCouldList(t *testing.T) {
	reg := securitysignal.Builtin()
	if off := RecordingSettingsOf(reg, DefaultSecuritySignalSettings()).DisabledCategories; len(off) != 0 {
		t.Fatalf("a section never saved switches off %q", off)
	}
	saved := SecuritySignalSettings{EnabledCategories: []string{"access", "platform"}}
	off := RecordingSettingsOf(reg, saved).DisabledCategories
	if slices.Contains(off, "access") || slices.Contains(off, "platform") || !slices.Contains(off, "content") {
		t.Fatalf("off %q", off)
	}
	for _, c := range off {
		if !slices.Contains(securitysignal.SwitchableCategories, c) {
			t.Fatalf("%q is off though no save could have listed it", c)
		}
	}
	if slices.Contains(off, "a_category_of_a_later_taxonomy") {
		t.Fatal("an unknown category is off")
	}
	// A stored list naming a category with no registered type keeps it.
	got := SecuritySignalSettingsFromValues(map[string]any{KeySecuritySignalsEnabledCategories: []any{"sandbox", "platform"}})
	if !slices.Contains(got.EnabledCategories, "sandbox") {
		t.Fatalf("stored sandbox dropped on read: %q", got.EnabledCategories)
	}
}
