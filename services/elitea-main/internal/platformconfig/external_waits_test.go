package platformconfig

import "testing"

// TestExternalWaitSettingsDefaultsAndBounds pins the owner's A1.5 decision:
// on, 6 h maximum, 3 h default, 25 parked runs per project, a 48 h bound.
func TestExternalWaitSettingsDefaultsAndBounds(t *testing.T) {
	defaults := ExternalWaitSettingsFromValues(Values{})
	if !defaults.Enabled || defaults.MaxMinutes != 360 || defaults.DefaultMinutes != 180 ||
		defaults.MaxParkedPerProject != 25 || defaults.WebhookRecheck {
		t.Fatalf("defaults = %+v", defaults)
	}
	clamped := ExternalWaitSettingsFromValues(Values{
		KeyApprovalsExternalWaits: false, KeyApprovalsExternalWaitMaxMinutes: 99999.0,
		KeyApprovalsExternalWaitDefaultMinutes: 0.0, KeyApprovalsExternalWaitMaxParkedPerProject: 5000.0,
	})
	if clamped.Enabled || clamped.MaxMinutes != 2880 || clamped.DefaultMinutes != 1 || clamped.MaxParkedPerProject != 1000 {
		t.Fatalf("clamped = %+v", clamped)
	}
	lowered := ExternalWaitSettingsFromValues(Values{
		KeyApprovalsExternalWaitMaxMinutes: 60.0, KeyApprovalsExternalWaitDefaultMinutes: 120.0,
	})
	if lowered.DefaultMinutes != 60 {
		t.Fatalf("default above maximum = %+v", lowered)
	}
}
