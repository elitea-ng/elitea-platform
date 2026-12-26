package platformconfig

import "testing"

func TestWebhookGrantsDefaultToAllowedAndAnyOtherSavedWordForbidsThem(t *testing.T) {
	// A store with no reader of the settings never guesses a yes.
	if DefaultWebhookGrantSettings().Allowed {
		t.Fatal("the fallback of a store with no settings reader must forbid every grant")
	}
	for name, values := range map[string]Values{
		"nothing saved":     {},
		"the person switch": {KeyApprovalsUnattendedGrants: true},
		"the text allowed":  {KeyApprovalsWebhookGrants: WebhookGrantsAllowed},
	} {
		if !WebhookGrantSettingsFromValues(values).Allowed {
			t.Fatalf("%s: the platform default is allowed", name)
		}
	}
	for name, values := range map[string]Values{
		"forbidden":    {KeyApprovalsWebhookGrants: WebhookGrantsForbidden},
		"another word": {KeyApprovalsWebhookGrants: "yes"},
		"a boolean":    {KeyApprovalsWebhookGrants: true},
		"upper case":   {KeyApprovalsWebhookGrants: "Allowed"},
		"empty":        {KeyApprovalsWebhookGrants: ""},
	} {
		if WebhookGrantSettingsFromValues(values).Allowed {
			t.Fatalf("%s: a saved value that is not `allowed` must forbid the grants", name)
		}
	}
}

func TestWebhookGrantLimitsClampAndTheDefaultStaysUnderTheMaximum(t *testing.T) {
	got := WebhookGrantSettingsFromValues(Values{})
	if got.MaxRunsPerHour != 20 || got.MaxUsesPerDay != 100 || got.SpendMultiplier != 10 ||
		got.DefaultDays != 30 || got.MaxDays != 90 {
		t.Fatalf("defaults = %+v", got)
	}
	got = WebhookGrantSettingsFromValues(Values{
		KeyWebhookGrantMaxDays: float64(10), KeyWebhookGrantDefaultDays: float64(40),
		KeyWebhookGrantMaxRunsPerHour: float64(0), KeyWebhookGrantMaxUsesPerDay: "many",
	})
	if got.DefaultDays != 10 || got.MaxRunsPerHour != 1 || got.MaxUsesPerDay != DefaultWebhookGrantUsesPerDay {
		t.Fatalf("clamp or fallback wrong: %+v", got)
	}
}

func TestWebhookGrantSpendPerDayIsTheTierCapTimesTheMultiplier(t *testing.T) {
	settings := DefaultWebhookGrantSettings()
	if got := settings.SpendPerDay(2.5); got != 25 {
		t.Fatalf("spend per day = %v, want 25", got)
	}
	if got := settings.SpendPerDay(0); got != 0 {
		t.Fatalf("a tier with no per-run cap has no default spend limit, got %v", got)
	}
}
