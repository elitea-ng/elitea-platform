package codingclients_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func wire(t *testing.T, values platformconfig.Values, boot codingclients.Boot) {
	t.Helper()
	codingclients.Wire(func(context.Context, codingclients.Querier) (platformconfig.Values, error) {
		return values, nil
	}, boot, nil)
	t.Cleanup(func() { codingclients.Wire(nil, codingclients.Boot{}, nil) })
}

func open(s codingclients.State) []bool {
	return []bool{s.Open(nativeauth.ResourceProjectMCP), s.Open(nativeauth.ResourceModel), s.Open(nativeauth.ResourceAdminMCP)}
}

// Absence is off: a section never saved, nothing wired, a source that fails and
// a value of the wrong type all leave both resources closed.
func TestAbsenceIsOff(t *testing.T) {
	ctx := t.Context()
	if got := open(codingclients.Settings(ctx)); slices.Contains(got, true) {
		t.Fatalf("nothing wired: %v", got)
	}
	wire(t, nil, codingclients.Boot{})
	if got := open(codingclients.Settings(ctx)); slices.Contains(got, true) {
		t.Fatalf("never saved: %v", got)
	}
	for _, v := range []any{"true", 1, "yes", nil, []any{true}} {
		wire(t, platformconfig.Values{codingclients.KeyProjectMCPEnabled: v, codingclients.KeyModelEnabled: v}, codingclients.Boot{})
		if got := open(codingclients.Settings(ctx)); slices.Contains(got, true) {
			t.Errorf("value %v read as on: %v", v, got)
		}
	}
	codingclients.Wire(func(context.Context, codingclients.Querier) (platformconfig.Values, error) {
		return platformconfig.Values{codingclients.KeyModelEnabled: true}, errors.New("the store is down")
	}, codingclients.Boot{}, nil)
	t.Cleanup(func() { codingclients.Wire(nil, codingclients.Boot{}, nil) })
	if got := open(codingclients.Settings(ctx)); slices.Contains(got, true) {
		t.Fatalf("unreadable section: %v", got)
	}
}

// The two switches are separate, and the administration endpoint is never
// decided here.
func TestTheSwitchesAreSeparate(t *testing.T) {
	wire(t, platformconfig.Values{codingclients.KeyProjectMCPEnabled: true}, codingclients.Boot{})
	if got := open(codingclients.Settings(t.Context())); !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("project MCP only: %v", got)
	}
	wire(t, platformconfig.Values{codingclients.KeyModelEnabled: true}, codingclients.Boot{})
	if got := open(codingclients.Settings(t.Context())); !slices.Equal(got, []bool{false, true, false}) {
		t.Fatalf("model only: %v", got)
	}
}

// The boot flag can only keep things closed or give a default.
func TestTheBootFlag(t *testing.T) {
	on := platformconfig.Values{codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true}
	wire(t, on, codingclients.Boot{ForceOff: true})
	got := codingclients.Settings(t.Context())
	if slices.Contains(open(got), true) || !got.ForcedOff {
		t.Fatalf("forced off: %+v", got)
	}
	// A true word is a default: it opens what was never saved and never
	// overrides what was saved.
	wire(t, nil, codingclients.Boot{DefaultOn: true})
	if got := open(codingclients.Settings(t.Context())); !slices.Equal(got, []bool{true, true, false}) {
		t.Fatalf("default on: %v", got)
	}
	wire(t, platformconfig.Values{codingclients.KeyModelEnabled: false}, codingclients.Boot{DefaultOn: true})
	if got := open(codingclients.Settings(t.Context())); !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("a saved off over a default on: %v", got)
	}
	// No opinion leaves the section in charge.
	wire(t, on, codingclients.Boot{})
	if got := open(codingclients.Settings(t.Context())); !slices.Equal(got, []bool{true, true, false}) {
		t.Fatalf("no opinion: %v", got)
	}
}

// The issuer and the consent window have the boot values as defaults and a
// saved value wins; the project MCP server is closed while the issuer is the
// governed one.
func TestIssuerAndConsentDefaults(t *testing.T) {
	boot := codingclients.Boot{Issuer: codingmeta.IssuerGovernedInbound, GovernedConfigured: true, ConsentMaxAge: time.Hour}
	on := platformconfig.Values{codingclients.KeyProjectMCPEnabled: true}
	wire(t, on, boot)
	got := codingclients.Settings(t.Context())
	if got.Issuer != codingmeta.IssuerGovernedInbound || got.Open(nativeauth.ResourceProjectMCP) || got.ConsentMaxAge != time.Hour {
		t.Fatalf("defaults: %+v", got)
	}
	wire(t, platformconfig.Values{
		codingclients.KeyProjectMCPEnabled: true, codingclients.KeyProjectMCPIssuer: "native", codingclients.KeyConsentMaxAge: 30.0,
	}, boot)
	got = codingclients.Settings(t.Context())
	if got.Issuer != codingmeta.IssuerNative || !got.Open(nativeauth.ResourceProjectMCP) || got.ConsentMaxAge != 30*time.Minute {
		t.Fatalf("saved: %+v", got)
	}
	// The default of a deployment without the governed issuer is native, and
	// the window is the amendment's 8 hours.
	wire(t, nil, codingclients.Boot{})
	got = codingclients.Settings(t.Context())
	if got.Issuer != codingmeta.IssuerNative || got.ConsentMaxAge != 8*time.Hour {
		t.Fatalf("zero boot: %+v", got)
	}
}

// A hand-written row never lifts a limit: out of range, fractional and mistyped
// values read as the default, and an idle time above its cap is cut to it.
func TestHandWrittenRowsNeverLiftALimit(t *testing.T) {
	wire(t, platformconfig.Values{
		codingclients.KeyConsentMaxAge: 5000.0, codingclients.KeyProjectMCPSessionDays: 91.0,
		codingclients.KeyModelSessionDays: 7.0, codingclients.KeyModelIdleDays: 30.0, codingclients.KeyProjectMCPIdleDays: "x",
	}, codingclients.Boot{})
	got := codingclients.Settings(t.Context())
	if got.ConsentMaxAge != 8*time.Hour || got.ProjectMCPLifetimes != (codingclients.Lifetimes{Idle: 14 * 24 * time.Hour, Session: 30 * 24 * time.Hour}) {
		t.Fatalf("out of range: %+v", got)
	}
	if got.ModelLifetimes.Idle != 7*24*time.Hour || got.ModelLifetimes.Session != 7*24*time.Hour {
		t.Fatalf("idle above the cap: %+v", got.ModelLifetimes)
	}
}

func TestDynamicRegistrationIsStoredAndOffByDefault(t *testing.T) {
	wire(t, nil, codingclients.Boot{DefaultOn: true})
	if codingclients.Settings(t.Context()).DynamicRegistration {
		t.Fatal("dynamic registration is on by default")
	}
	wire(t, platformconfig.Values{codingclients.KeyDynamicRegistration: true}, codingclients.Boot{})
	if !codingclients.Settings(t.Context()).DynamicRegistration {
		t.Fatal("a saved dynamic registration is not read")
	}
}

// The lifetimes a new session carries are the section's at that moment.
func TestLifetimeSource(t *testing.T) {
	wire(t, platformconfig.Values{codingclients.KeyModelIdleDays: 3.0, codingclients.KeyModelSessionDays: 10.0}, codingclients.Boot{})
	got, ok := (codingclients.LifetimeSource{}).ResourceLifetimes(t.Context(), nil, nativeauth.ResourceModel)
	if !ok || got.Idle != 3*24*time.Hour || got.Session != 10*24*time.Hour {
		t.Fatalf("model: %+v %v", got, ok)
	}
	if _, ok := (codingclients.LifetimeSource{}).ResourceLifetimes(t.Context(), nil, nativeauth.ResourceAdminMCP); ok {
		t.Fatal("the administration endpoint has no setting")
	}
}

// Every refusal code the section's resources and the registration endpoint raise
// is registered, with the sentence a person reads.
func TestTheRefusalCodesAreRegistered(t *testing.T) {
	for _, code := range append(slices.Clone(codingclients.RegistrationRefusals),
		faults.NativeAuthResourceNotAllowed, faults.NativeAuthResourceDisabled) {
		if !strings.HasPrefix(string(code), "native_auth.") || code.Sentence() == "" {
			t.Errorf("%s has no registered sentence", code)
		}
	}
	for _, want := range []string{"native_auth.resource_not_allowed", "native_auth.resource_disabled",
		"native_auth.registration_disabled", "native_auth.registration_rate_limited", "native_auth.registration_invalid"} {
		found := false
		for _, entry := range faults.Registry() {
			found = found || entry.Code == want
		}
		if !found {
			t.Errorf("%s is not in the registry", want)
		}
	}
}
