package platformconfig

import (
	"strings"
	"testing"
)

func TestClientTelemetryDefaultsAreTheADRDecision(t *testing.T) {
	got := DefaultClientTelemetryPolicy()
	want := ClientTelemetryPolicy{
		Web: TelemetryDefaultOn, Desktop: TelemetryDefaultOff, Mobile: TelemetryDefaultOff,
		Level: TelemetryLevelErrors,
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if fromNothing := ClientTelemetryPolicyFromValues(Values{}); fromNothing != want {
		t.Fatalf("an unsaved section = %+v, want the defaults %+v", fromNothing, want)
	}
}

func TestClientTelemetryValuesValidate(t *testing.T) {
	for _, policy := range TelemetryPolicyValues() {
		for _, key := range []string{KeyTelemetryWebPolicy, KeyTelemetryDesktopPolicy, KeyTelemetryMobilePolicy} {
			if reason := ValidateClientTelemetryValues(map[string]any{key: policy}); reason != "" {
				t.Errorf("%s=%s refused: %s", key, policy, reason)
			}
		}
	}
	for _, level := range TelemetryLevelValues() {
		if reason := ValidateClientTelemetryValues(map[string]any{KeyTelemetryDefaultLevel: level}); reason != "" {
			t.Errorf("default_level=%s refused: %s", level, reason)
		}
	}
	for name, values := range map[string]map[string]any{
		"unknown policy":       {KeyTelemetryWebPolicy: "sometimes"},
		"case folded policy":   {KeyTelemetryDesktopPolicy: "Required"},
		"padded policy":        {KeyTelemetryMobilePolicy: " default_on"},
		"policy of wrong type": {KeyTelemetryMobilePolicy: true},
		"off is not a level":   {KeyTelemetryDefaultLevel: "off"},
		"unknown level":        {KeyTelemetryDefaultLevel: "everything"},
		"level of wrong type":  {KeyTelemetryDefaultLevel: 1},
	} {
		reason := ValidateClientTelemetryValues(values)
		if reason == "" {
			t.Errorf("%s: %v was accepted", name, values)
			continue
		}
		for key := range values {
			if !strings.Contains(reason, key) {
				t.Errorf("%s: the refusal %q does not name %s", name, reason, key)
			}
		}
	}
}

func TestClientTelemetryOverlayKeepsDefaultsForInvalidStoredValues(t *testing.T) {
	got := ClientTelemetryPolicyFromValues(Values{
		KeyTelemetryWebPolicy:     TelemetryForbidden,
		KeyTelemetryDesktopPolicy: "nonsense",
		KeyTelemetryMobilePolicy:  TelemetryRequired,
		KeyTelemetryDefaultLevel:  TelemetryLevelErrorsAndPerformance,
	})
	want := ClientTelemetryPolicy{
		Web: TelemetryForbidden, Desktop: TelemetryDefaultOff, Mobile: TelemetryRequired,
		Level: TelemetryLevelErrorsAndPerformance,
	}
	if got != want {
		t.Fatalf("overlay = %+v, want %+v", got, want)
	}
	if entry := got.Entry(got.Mobile); entry != (ClientTelemetry{Policy: TelemetryRequired, Level: TelemetryLevelErrorsAndPerformance}) {
		t.Fatalf("entry = %+v", entry)
	}
	if bad := ClientTelemetryPolicyFromValues(Values{KeyTelemetryDefaultLevel: "off"}); bad.Level != TelemetryLevelErrors {
		t.Fatalf("a stored level outside the enumeration must keep the default, got %q", bad.Level)
	}
}
