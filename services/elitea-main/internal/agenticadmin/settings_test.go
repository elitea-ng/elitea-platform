package agenticadmin_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func wire(t *testing.T, src agenticadmin.Source, force bool) {
	t.Helper()
	agenticadmin.Wire(src, force, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { agenticadmin.Wire(nil, false, nil) })
}

func values(v map[string]any) agenticadmin.Source {
	return func(context.Context) (platformconfig.Values, error) { return platformconfig.Values(v), nil }
}

func assertOff(t *testing.T, got agenticadmin.State, why string) {
	t.Helper()
	if got.Enabled || got.WritesEnabled || got.AssistantEnabled || got.CriticalInClient ||
		got.PersonalDataExternal || got.AssistantModelInternal {
		t.Fatalf("%s: a switch is on: %+v", why, got)
	}
	if got.RateLimits != (agenticadmin.RateLimits{PlansPerHour: 30, AppliesPerHour: 10, ReadsPerHour: 600}) ||
		got.PendingPerPerson != 20 || got.PendingPerDeployment != 500 {
		t.Fatalf("%s: the limits are not the defaults: %+v", why, got)
	}
}

// A fresh install reads every setting off, with the ADR defaults.
func TestAFreshInstallReadsEverySettingOff(t *testing.T) {
	assertOff(t, agenticadmin.Defaults(), "defaults")
	assertOff(t, agenticadmin.FromValues(nil, false), "no rows")
	assertOff(t, agenticadmin.FromValues(platformconfig.Values{}, false), "empty section")
	wire(t, values(nil), false)
	assertOff(t, agenticadmin.Settings(t.Context()), "section never saved")
}

// Before Wire runs, the surface is off.
func TestAnUnwiredSourceIsOff(t *testing.T) {
	agenticadmin.Wire(nil, false, nil)
	assertOff(t, agenticadmin.Settings(t.Context()), "no source")
}

// An unreadable section is off, never an error a caller could skip.
func TestAnUnreadableSectionIsOff(t *testing.T) {
	wire(t, func(context.Context) (platformconfig.Values, error) {
		// A source that returns values and an error must not lend the values.
		return platformconfig.Values{agenticadmin.KeyEnabled: true, agenticadmin.KeyWritesEnabled: true}, errors.New("connection reset")
	}, false)
	assertOff(t, agenticadmin.Settings(t.Context()), "read error")
}

// An unknown or mistyped value is off, whatever it looks like.
func TestAnUnknownValueIsOff(t *testing.T) {
	for name, raw := range map[string]any{
		"string true": "true", "string on": "on", "number one": float64(1), "int one": 1,
		"null": nil, "list": []any{true}, "object": map[string]any{"enabled": true}, "yes": "yes", "empty": "",
	} {
		for _, key := range agenticadmin.Switches {
			got := agenticadmin.FromValues(platformconfig.Values{key: raw}, false)
			assertOff(t, got, name+" for "+key)
		}
	}
	// Only the JSON boolean true is on.
	if !agenticadmin.FromValues(platformconfig.Values{agenticadmin.KeyEnabled: true}, false).Enabled {
		t.Fatal("true did not turn the endpoint on")
	}
}

// A hand-written limit that is mistyped, fractional, below the floor or above
// the ceiling reads as the default: a row never lifts a limit.
func TestAnOutOfRangeLimitReadsAsTheDefault(t *testing.T) {
	for name, raw := range map[string]any{
		"above the ceiling": float64(121), "huge": float64(1e12), "zero": float64(0), "negative": float64(-5),
		"fraction": 7.5, "string": "100", "bool": true, "null": nil,
	} {
		got := agenticadmin.FromValues(platformconfig.Values{agenticadmin.KeyPlansPerHour: raw}, false)
		if got.RateLimits.PlansPerHour != 30 {
			t.Errorf("%s: plans per hour %d, want the default 30", name, got.RateLimits.PlansPerHour)
		}
	}
	got := agenticadmin.FromValues(platformconfig.Values{
		agenticadmin.KeyPlansPerHour: float64(120), agenticadmin.KeyAppliesPerHour: float64(40),
		agenticadmin.KeyReadsPerHour: float64(2400), agenticadmin.KeyPendingPerPerson: float64(1),
		agenticadmin.KeyPendingPerDeployment: float64(500),
	}, false)
	if got.RateLimits != (agenticadmin.RateLimits{PlansPerHour: 120, AppliesPerHour: 40, ReadsPerHour: 2400}) ||
		got.PendingPerPerson != 1 || got.PendingPerDeployment != 500 {
		t.Fatalf("limits at their bounds not read: %+v", got)
	}
}

// A switch that depends on another is off without it.
func TestDependentSettingsAreOffWithoutTheirParent(t *testing.T) {
	all := platformconfig.Values{
		agenticadmin.KeyEnabled: false, agenticadmin.KeyWritesEnabled: true, agenticadmin.KeyAssistantEnabled: true,
		agenticadmin.KeyCriticalInClient: true, agenticadmin.KeyPersonalDataExternal: true,
	}
	got := agenticadmin.FromValues(all, false)
	if got.Enabled || got.WritesEnabled || got.AssistantEnabled || got.CriticalInClient || got.PersonalDataExternal {
		t.Fatalf("settings behind an off endpoint are on: %+v", got)
	}
	all[agenticadmin.KeyEnabled] = true
	all[agenticadmin.KeyWritesEnabled] = false
	got = agenticadmin.FromValues(all, false)
	if !got.Enabled || got.WritesEnabled || got.CriticalInClient || !got.AssistantEnabled || !got.PersonalDataExternal {
		t.Fatalf("the client apply is on without plans: %+v", got)
	}
}

// The boot flag forces enabled off whatever the section says.
func TestTheBootFlagForcesEnabledOff(t *testing.T) {
	on := platformconfig.Values{
		agenticadmin.KeyEnabled: true, agenticadmin.KeyWritesEnabled: true, agenticadmin.KeyAssistantEnabled: true,
		agenticadmin.KeyCriticalInClient: true, agenticadmin.KeyPersonalDataExternal: true,
	}
	wire(t, values(on), false)
	if got := agenticadmin.Settings(t.Context()); !got.Enabled || !got.WritesEnabled || got.ForcedOff {
		t.Fatalf("without the flag: %+v", got)
	}
	wire(t, values(on), true)
	got := agenticadmin.Settings(t.Context())
	assertOff(t, got, "flag set")
	if !got.ForcedOff {
		t.Fatal("the state does not say it was forced off")
	}
}

func TestParseForceOff(t *testing.T) {
	for raw, want := range map[string]bool{
		"": false, " ": false, "0": false, "false": false, "FALSE": false, "no": false, "off": false,
		"1": true, "true": true, "True": true, "yes": true, "on": true,
		// A typo errs toward off: the flag's job is to switch the surface off.
		"ture": true, "enabled": true, "2": true,
	} {
		if got := agenticadmin.ParseForceOff(raw); got != want {
			t.Errorf("ParseForceOff(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestWirePoolReadsTheFlag(t *testing.T) {
	env := map[string]string{agenticadmin.ForceOffEnv: "true"}
	agenticadmin.WirePool(nil, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { agenticadmin.Wire(nil, false, nil) })
	if got := agenticadmin.Settings(t.Context()); !got.ForcedOff || got.Enabled {
		t.Fatalf("%+v", got)
	}
}

// The section has no client list (ADR-0064 Amendment 1): neither a field nor
// a state member names one.
func TestTheSectionHasNoClientList(t *testing.T) {
	keys := []string{agenticadmin.KeyEnabled, agenticadmin.KeyWritesEnabled, agenticadmin.KeyAssistantEnabled,
		agenticadmin.KeyCriticalInClient, agenticadmin.KeyPersonalDataExternal, agenticadmin.KeyAssistantModelInternal,
		agenticadmin.KeyAssistantModel}
	for _, l := range agenticadmin.Limits {
		keys = append(keys, l.Key)
	}
	for _, key := range keys {
		if slices.Contains([]string{"allowed_clients", "clients", "client_ids"}, key) {
			t.Errorf("key %q is a client list", key)
		}
	}
	if got := agenticadmin.ValidateValues(map[string]any{"allowed_clients": []any{"x"}}); got != "" {
		// Unknown keys are the generic validator's, which refuses them; the
		// package adds no rule that would accept one.
		t.Errorf("the package validates a client list: %q", got)
	}
}

func TestLimitCeilingsAreFourTimesTheDefaults(t *testing.T) {
	for _, l := range []agenticadmin.Limit{agenticadmin.PlansPerHour, agenticadmin.AppliesPerHour, agenticadmin.ReadsPerHour} {
		if l.Ceiling != 4*l.Default {
			t.Errorf("%s ceiling %d is not 4 x %d", l.Key, l.Ceiling, l.Default)
		}
	}
	if agenticadmin.PlansPerHour.Ceiling != 120 || agenticadmin.AppliesPerHour.Ceiling != 40 || agenticadmin.ReadsPerHour.Ceiling != 2400 {
		t.Error("the ceilings are not 120, 40 and 2400")
	}
	// The pending caps can be lowered, never raised past their default.
	for _, l := range []agenticadmin.Limit{agenticadmin.PendingPerPerson, agenticadmin.PendingPerDeployment} {
		if l.Ceiling != l.Default {
			t.Errorf("%s can be raised past its default", l.Key)
		}
	}
}
