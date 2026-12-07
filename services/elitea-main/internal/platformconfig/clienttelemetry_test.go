package platformconfig

import (
	"context"
	"errors"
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

// A failed read of the client_telemetry section keeps the native policy that
// loaded (review finding: one optional section must not cost the device lock
// and minimum version) and forbids telemetry for every kind.
func TestNativePolicyKeepsItsValuesWhenTheTelemetryReadFails(t *testing.T) {
	policy, err := LoadNativeClientPolicyVia(t.Context(), func(_ context.Context, _ string, args ...any) (Rows, error) {
		if args[0] == SectionClientTelemetry {
			return nil, errors.New("connection lost")
		}
		return &fakeRows{rows: [][2]string{{KeyNativeMinClientVersion, `"2.1.0"`}}}, nil
	})
	if err != nil {
		t.Fatalf("err = %v, want the native policy kept", err)
	}
	if policy.MinClientVersion != "2.1.0" {
		t.Errorf("min_client_version = %q, want the stored 2.1.0", policy.MinClientVersion)
	}
	if policy.Telemetry != UnreadableClientTelemetryPolicy() {
		t.Errorf("telemetry = %+v, want every kind forbidden", policy.Telemetry)
	}
	for _, kind := range []string{policy.Telemetry.Web, policy.Telemetry.Desktop, policy.Telemetry.Mobile} {
		if kind != TelemetryForbidden {
			t.Errorf("unreadable policy has %q, want forbidden", kind)
		}
	}
	if _, err := LoadNativeClientPolicyVia(t.Context(), func(context.Context, string, ...any) (Rows, error) {
		return nil, errors.New("connection lost")
	}); err == nil {
		t.Error("a failed read of the native section itself must still answer its error")
	}
}
