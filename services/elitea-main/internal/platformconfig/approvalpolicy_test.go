package platformconfig

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

func TestApprovalPolicySettingsDefaults(t *testing.T) {
	t.Parallel()
	settings := ApprovalPolicySettingsFromValues(Values{})
	if got := settings.Policy.CategoriesFor(agentlifecycle.TierHigh); len(got) != 3 {
		t.Fatalf("high = %v", got)
	}
	if len(settings.Policy.RequireHITL) != 0 {
		t.Fatalf("require hitl = %v", settings.Policy.RequireHITL)
	}
}

// A section nobody saved and a section saved with only default values give
// the same policy: the defaults apply without a save.
func TestApprovalPolicySettingsSavedDefaultsEqualUnsaved(t *testing.T) {
	t.Parallel()
	saved := ApprovalPolicySettingsFromValues(Values{KeyApprovalRequireHITLTiers: []any{}})
	for _, settings := range []ApprovalPolicySettings{saved, ApprovalPolicySettingsFromValues(nil)} {
		for _, tier := range agentlifecycle.Tiers {
			if !reflect.DeepEqual(settings.Policy.CategoriesFor(tier), DefaultApprovalPolicySettings().Policy.CategoriesFor(tier)) {
				t.Fatalf("%s = %v", tier, settings.Policy.CategoriesFor(tier))
			}
		}
		if len(settings.Policy.RequireHITL) != 0 {
			t.Fatalf("require hitl = %v", settings.Policy.RequireHITL)
		}
	}
	if len(saved.Policy.CategoriesFor(agentlifecycle.TierCritical)) != 3 || len(saved.Policy.CategoriesFor(agentlifecycle.TierLow)) != 0 {
		t.Fatalf("saved = %+v", saved)
	}
}

func TestApprovalPolicySettingsFromValues(t *testing.T) {
	t.Parallel()
	settings := ApprovalPolicySettingsFromValues(Values{
		"low_approval_categories":      []any{"payment"},
		"medium_approval_categories":   []any{"external_send", "admin", "delete", "external_send"},
		"high_approval_categories":     []any{},
		"critical_approval_categories": "everything",
		KeyApprovalRequireHITLTiers:    []any{"critical", "extreme", "high"},
	})
	for tier, want := range map[agentlifecycle.Tier][]toolcategory.Category{
		agentlifecycle.TierLow:      {toolcategory.Payment},
		agentlifecycle.TierMedium:   {toolcategory.Delete, toolcategory.ExternalSend},
		agentlifecycle.TierHigh:     {},
		agentlifecycle.TierCritical: {toolcategory.Delete, toolcategory.ExternalSend, toolcategory.Payment},
	} {
		if got := settings.Policy.CategoriesFor(tier); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", tier, got, want)
		}
	}
	if !reflect.DeepEqual(settings.Policy.RequireHITL, []agentlifecycle.Tier{agentlifecycle.TierCritical, agentlifecycle.TierHigh}) {
		t.Errorf("require hitl = %v", settings.Policy.RequireHITL)
	}
}
