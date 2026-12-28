package signalconfig

import (
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

var severities = []securitysignal.Severity{
	securitysignal.SeverityInfo, securitysignal.SeverityLow, securitysignal.SeverityMedium,
	securitysignal.SeverityHigh, securitysignal.SeverityCritical,
}

const (
	authzDenied       = "access.authz_denied"       // one row, rejected: low
	escalationRefused = "access.escalation_refused" // rejected rows by refusal_code
)

func mustParse(t *testing.T, entry string) SeverityOverride {
	t.Helper()
	o, err := ParseSeverityOverride(entry)
	if err != nil {
		t.Fatalf("parse %q: %v", entry, err)
	}
	return o
}

// A project override below the platform value is refused; equal and higher
// are accepted, over the five severities, with the platform override
// present (medium) and absent (the registry's low).
func TestProjectOverrideCanOnlyRaise(t *testing.T) {
	reg := securitysignal.Builtin()
	for _, platform := range []struct {
		name      string
		overrides []SeverityOverride
		floor     securitysignal.Severity
	}{
		{"absent", nil, securitysignal.SeverityLow},
		{"present", []SeverityOverride{mustParse(t, authzDenied+"=medium")}, securitysignal.SeverityMedium},
	} {
		set := NewSeverityOverrideSet(reg, platform.overrides, nil)
		for _, rowKey := range []string{"", "rejected"} {
			for _, sev := range severities {
				err := set.CheckProjectOverride(SeverityOverride{Type: authzDenied, RowKey: rowKey, Severity: sev})
				wantRefused := sev.Rank() < platform.floor.Rank()
				if (err != nil) != wantRefused {
					t.Errorf("platform %s, row %q, project %s: err = %v, want refused %v", platform.name, rowKey, sev, err, wantRefused)
				}
				if err != nil && !errors.Is(err, ErrInvalidSeverityOverride) {
					t.Errorf("refusal is not ErrInvalidSeverityOverride: %v", err)
				}
			}
		}
	}
}

// The effective value is the higher of the platform and the project: a
// later platform raise above a project row wins.
func TestEffectiveSeverityLayers(t *testing.T) {
	reg := securitysignal.Builtin()
	project := []ProjectSeverityOverride{{ProjectID: objectids.ProjectIDFromTestNumber(5), SeverityOverride: mustParse(t, authzDenied+"=high")}}
	cases := []struct {
		name     string
		platform string
		project  int64
		want     securitysignal.Severity
	}{
		{"registry", "", 0, securitysignal.SeverityLow},
		{"platform raises", authzDenied + "=medium", 0, securitysignal.SeverityMedium},
		{"platform lowers", authzDenied + "=info", 0, securitysignal.SeverityInfo},
		{"project above platform", authzDenied + "=medium", 5, securitysignal.SeverityHigh},
		{"other project", authzDenied + "=medium", 6, securitysignal.SeverityMedium},
		{"platform above project", authzDenied + "=critical", 5, securitysignal.SeverityCritical},
		{"platform partition has no project rows", "", 0, securitysignal.SeverityLow},
	}
	for _, tc := range cases {
		var platform []SeverityOverride
		if tc.platform != "" {
			platform = append(platform, mustParse(t, tc.platform))
		}
		set := NewSeverityOverrideSet(reg, platform, project)
		got, err := set.EffectiveSeverity(authzDenied, securitysignal.DispositionRejected, "", objectids.ProjectIDFromTestNumber(uint64(tc.project)))
		if err != nil || got != tc.want {
			t.Errorf("%s: got %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}
}

// An override of an unknown type or row is refused, naming the rows; one
// row leaves the other rows at the registry value; all rows changes all.
func TestOverrideRowsAndUnknownTargets(t *testing.T) {
	reg := securitysignal.Builtin()
	for entry, want := range map[string]string{
		"access.no_such_type=high":                "is not registered",
		escalationRefused + ":blocked=high":       "its rows are rejected:role_self_escalation",
		escalationRefused + ":rejected:nope=high": "has no row \"rejected:nope\"",
		authzDenied + ":rejected:anything=high":   "its rows are rejected",
		authzDenied + ":flagged=critical":         "has no row \"flagged\"",
	} {
		_, err := ValidatePlatformOverrides(reg, []SeverityOverride{mustParse(t, entry)})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want it to contain %q", entry, err, want)
		}
	}

	one := NewSeverityOverrideSet(reg, []SeverityOverride{mustParse(t, escalationRefused+":rejected:role_self_escalation=critical")}, nil)
	all := NewSeverityOverrideSet(reg, []SeverityOverride{mustParse(t, escalationRefused+"=critical")}, nil)
	for _, value := range []string{"role_self_escalation", "role_permission_reserved", "role_self_assignment", "some_other_code"} {
		def, err := reg.DefaultSeverity(escalationRefused, securitysignal.DispositionRejected, value)
		if err != nil {
			t.Fatal(err)
		}
		gotOne, _ := one.EffectiveSeverity(escalationRefused, securitysignal.DispositionRejected, value, objectids.ProjectID{})
		wantOne := def
		if value == "role_self_escalation" {
			wantOne = securitysignal.SeverityCritical
		}
		if gotOne != wantOne {
			t.Errorf("one-row override, %s: got %s, want %s", value, gotOne, wantOne)
		}
		if gotAll, _ := all.EffectiveSeverity(escalationRefused, securitysignal.DispositionRejected, value, objectids.ProjectID{}); gotAll != securitysignal.SeverityCritical {
			t.Errorf("all-rows override, %s: got %s, want critical", value, gotAll)
		}
	}
	// A one-row override wins over a whole-type one; the AnyValue row is
	// the disposition's key.
	both := NewSeverityOverrideSet(reg, []SeverityOverride{
		mustParse(t, escalationRefused+"=critical"), mustParse(t, escalationRefused+":rejected=info"),
	}, nil)
	if got, _ := both.EffectiveSeverity(escalationRefused, securitysignal.DispositionRejected, "some_other_code", objectids.ProjectID{}); got != securitysignal.SeverityInfo {
		t.Errorf("AnyValue row override: got %s, want info", got)
	}
	if got, _ := both.EffectiveSeverity(escalationRefused, securitysignal.DispositionRejected, "role_self_escalation", objectids.ProjectID{}); got != securitysignal.SeverityCritical {
		t.Errorf("exact row under a whole-type override: got %s, want critical", got)
	}
	if _, err := ValidatePlatformOverrides(reg, []SeverityOverride{
		mustParse(t, authzDenied+"=high"), mustParse(t, authzDenied+" = low"),
	}); err == nil || !strings.Contains(err.Error(), "repeats") {
		t.Errorf("a repeated entry: err = %v", err)
	}
}

// A floor type's override can never be below its default.
func TestFloorTypeOverrideNeverBelowDefault(t *testing.T) {
	reg := securitysignal.Builtin()
	const floor = "platform.signal_dropped" // high
	if !securitysignal.IsFloorType(floor) {
		t.Fatalf("%s is not a floor type", floor)
	}
	for _, sev := range severities {
		_, err := ValidatePlatformOverrides(reg, []SeverityOverride{{Type: floor, Severity: sev}})
		if wantRefused := sev.Rank() < securitysignal.SeverityHigh.Rank(); (err != nil) != wantRefused {
			t.Errorf("%s=%s: err = %v, want refused %v", floor, sev, err, wantRefused)
		}
	}
	// A hand-written row below the floor never changes the severity.
	set := NewSeverityOverrideSet(reg, []SeverityOverride{{Type: floor, Severity: securitysignal.SeverityLow}}, nil)
	t0, _ := reg.Lookup(floor)
	got, _ := set.EffectiveSeverity(floor, t0.Dispositions[0], "", objectids.ProjectID{})
	if got.Rank() < securitysignal.SeverityHigh.Rank() {
		t.Errorf("floor type read below its default: %s", got)
	}
}

// Malformed entries are refused with the part that is wrong, never the
// whole entry.
func TestParseSeverityOverrideErrors(t *testing.T) {
	secret := "do-not-echo-this-value"
	for entry, want := range map[string]string{
		"access.authz_denied":              "needs the form",
		"access.authz_denied=urgent":       "severity that is not",
		"a:b:c:d=high":                     "more than",
		"access.authz_denied::=high":       "empty part",
		secret + "=" + secret:              "severity that is not",
		strings.Repeat("x", 300) + "=high": "longer than",
	} {
		_, err := ParseSeverityOverride(entry)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40q: err = %v, want %q", entry, err, want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("the error echoes the entry: %v", err)
		}
	}
	if o := mustParse(t, " access.escalation_refused : rejected : role_self_escalation = high "); o.String() !=
		"access.escalation_refused:rejected:role_self_escalation=high" {
		t.Errorf("round trip = %q", o.String())
	}
}

// The typed reader returns the documented defaults before any save, and
// reads what the save path accepts.
func TestSecuritySignalSettingsDefaultsAndReader(t *testing.T) {
	got := SecuritySignalSettingsFromValues(platformconfig.Values{})
	if got.CoalescingWindow != 60*time.Second || got.ContentLevelCeiling != "metadata" ||
		got.DefaultIdentityMode != "identified" || got.AddressTruncation != "truncated" || len(got.SeverityOverrides) != 0 ||
		got.DisclosureText != platformconfig.DefaultSecurityDisclosureText || got.NoticeShowControlName {
		t.Errorf("defaults = %+v", got)
	}
	if want := SignalCategories(securitysignal.Builtin()); fmt.Sprint(got.EnabledCategories) != fmt.Sprint(want) {
		t.Errorf("enabled categories = %v, want every category %v", got.EnabledCategories, want)
	}
	read := SecuritySignalSettingsFromValues(platformconfig.Values{
		KeySecuritySignalsEnabledCategories:     []any{"access", "nope"},
		KeySecuritySignalsSeverityOverrides:     []any{authzDenied + "=high", "malformed"},
		KeySecuritySignalsCoalescingWindow:      float64(120),
		KeySecuritySignalsContentLevelCeiling:   "excerpt",
		KeySecuritySignalsDefaultIdentityMode:   "pseudonymous",
		KeySecuritySignalsAddressTruncation:     "full",
		KeySecuritySignalsNoticeShowControlName: true,
	})
	if !read.NoticeShowControlName {
		t.Errorf("notice_show_control_name is not read: %+v", read)
	}
	if fmt.Sprint(read.EnabledCategories) != "[access platform]" || len(read.SeverityOverrides) != 1 ||
		read.CoalescingWindow != 2*time.Minute || read.ContentLevelCeiling != "excerpt" ||
		read.DefaultIdentityMode != "pseudonymous" || read.AddressTruncation != "full" {
		t.Errorf("read = %+v", read)
	}
}

// Invalid values are refused with a message that names the key.
func TestValidateSecuritySignalsValues(t *testing.T) {
	reg := securitysignal.Builtin()
	for name, tc := range map[string]struct {
		values map[string]any
		key    string
	}{
		"severity urgent":   {map[string]any{KeySecuritySignalsSeverityOverrides: []any{authzDenied + "=urgent"}}, KeySecuritySignalsSeverityOverrides},
		"window 0":          {map[string]any{KeySecuritySignalsCoalescingWindow: float64(0)}, KeySecuritySignalsCoalescingWindow},
		"window too large":  {map[string]any{KeySecuritySignalsCoalescingWindow: float64(3601)}, KeySecuritySignalsCoalescingWindow},
		"window fraction":   {map[string]any{KeySecuritySignalsCoalescingWindow: float64(10.5)}, KeySecuritySignalsCoalescingWindow},
		"ceiling all":       {map[string]any{KeySecuritySignalsContentLevelCeiling: "all"}, KeySecuritySignalsContentLevelCeiling},
		"mode":              {map[string]any{KeySecuritySignalsDefaultIdentityMode: "anonymous"}, KeySecuritySignalsDefaultIdentityMode},
		"truncation":        {map[string]any{KeySecuritySignalsAddressTruncation: "/16"}, KeySecuritySignalsAddressTruncation},
		"platform removed":  {map[string]any{KeySecuritySignalsEnabledCategories: []any{"access"}}, KeySecuritySignalsEnabledCategories},
		"unknown category":  {map[string]any{KeySecuritySignalsEnabledCategories: []any{"platform", "x"}}, KeySecuritySignalsEnabledCategories},
		"floor lowered":     {map[string]any{KeySecuritySignalsSeverityOverrides: []any{"platform.chain_broken=high"}}, KeySecuritySignalsSeverityOverrides},
		"too many":          {map[string]any{KeySecuritySignalsSeverityOverrides: make([]any, MaxSeverityOverrides+1)}, KeySecuritySignalsSeverityOverrides},
		"not a list":        {map[string]any{KeySecuritySignalsSeverityOverrides: "x=high"}, KeySecuritySignalsSeverityOverrides},
		"disclosure long":   {map[string]any{KeySecuritySignalsDisclosureText: strings.Repeat("a", 501)}, KeySecuritySignalsDisclosureText},
		"disclosure html":   {map[string]any{KeySecuritySignalsDisclosureText: "<script>x</script>"}, KeySecuritySignalsDisclosureText},
		"control name text": {map[string]any{KeySecuritySignalsNoticeShowControlName: "true"}, KeySecuritySignalsNoticeShowControlName},
		"control name num":  {map[string]any{KeySecuritySignalsNoticeShowControlName: float64(1)}, KeySecuritySignalsNoticeShowControlName},
	} {
		reason := ValidateSecuritySignalsValues(reg, tc.values)
		if !strings.Contains(reason, fmt.Sprintf("%q", tc.key)) {
			t.Errorf("%s: reason %q does not name %q", name, reason, tc.key)
		}
	}
	if reason := ValidateSecuritySignalsValues(reg, map[string]any{
		KeySecuritySignalsEnabledCategories:     []any{"platform", "access"},
		KeySecuritySignalsSeverityOverrides:     []any{authzDenied + "=high", "platform.chain_broken=critical"},
		KeySecuritySignalsCoalescingWindow:      float64(10),
		KeySecuritySignalsContentLevelCeiling:   "reference",
		KeySecuritySignalsDefaultIdentityMode:   "pseudonymous",
		KeySecuritySignalsAddressTruncation:     "full",
		KeySecuritySignalsDisclosureText:        "",
		KeySecuritySignalsNoticeShowControlName: false,
	}); reason != "" {
		t.Errorf("a valid section is refused: %s", reason)
	}
}

// The chart's boot defaults (ADR-0058 E0.10b) are the section's defaults
// for a key never saved; a saved key wins over them.
func TestBootDefaultsAreTheSectionDefaultsUntilAKeyIsSaved(t *testing.T) {
	t.Cleanup(func() { SetBootDefaults(nil) })
	cfg, err := securitysignal.ConfigFromEnv(func(k string) (string, bool) {
		v, ok := map[string]string{
			securitysignal.DefaultIdentityModeEnv:   "pseudonymous",
			securitysignal.AddressTruncationEnv:     "full",
			securitysignal.CoalescingWindowEnv:      "300",
			securitysignal.ContentLevelCeilingEnv:   "reference",
			securitysignal.EnabledCategoriesEnv:     "access,platform",
			securitysignal.NoticeShowControlNameEnv: "true",
		}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	SetBootDefaults(&cfg)
	got := SecuritySignalSettingsFromValues(platformconfig.Values{})
	if got.DefaultIdentityMode != IdentityModePseudonymous || got.AddressTruncation != AddressFull ||
		got.CoalescingWindow != 5*time.Minute || got.ContentLevelCeiling != ContentLevelReference ||
		strings.Join(got.EnabledCategories, ",") != "access,platform" || !got.NoticeShowControlName {
		t.Fatalf("the chart values are not the defaults: %+v", got)
	}
	// The chat notice reads the same boot default (platformconfig holds it).
	if !platformconfig.SecurityNoticeSettingsFromValues(nil).ShowControlName {
		t.Fatal("the notice settings do not read the chart's notice_show_control_name")
	}
	if platformconfig.SecurityNoticeSettingsFromValues(platformconfig.Values{
		KeySecuritySignalsNoticeShowControlName: false,
	}).ShowControlName {
		t.Fatal("a saved notice_show_control_name does not win over the chart value")
	}
	saved := SecuritySignalSettingsFromValues(platformconfig.Values{
		KeySecuritySignalsDefaultIdentityMode: IdentityModeIdentified,
		KeySecuritySignalsAddressTruncation:   AddressTruncated,
	})
	if saved.DefaultIdentityMode != IdentityModeIdentified || saved.AddressTruncation != AddressTruncated ||
		saved.CoalescingWindow != 5*time.Minute {
		t.Fatalf("a saved key does not win: %+v", saved)
	}
	SetBootDefaults(nil)
	if d := DefaultSecuritySignalSettings(); d.DefaultIdentityMode != IdentityModeIdentified || d.AddressTruncation != AddressTruncated ||
		d.NoticeShowControlName || platformconfig.DefaultSecurityNoticeShowControlName() {
		t.Fatalf("the code defaults are not restored: %+v", d)
	}
}

// AC (E7.4): only a switch to full widens the export; staying full or going
// back to truncated does not. The value before a save is the stored key,
// else the boot default.
func TestWidensAddressExport(t *testing.T) {
	t.Cleanup(func() { SetBootDefaults(nil) })
	full := map[string]any{KeySecuritySignalsAddressTruncation: AddressFull}
	truncated := map[string]any{KeySecuritySignalsAddressTruncation: AddressTruncated}
	if !WidensAddressExport(platformconfig.Values{}, full) {
		t.Fatal("truncated (default) -> full does not widen")
	}
	if WidensAddressExport(platformconfig.Values{KeySecuritySignalsAddressTruncation: AddressFull}, full) {
		t.Fatal("full -> full widens")
	}
	if WidensAddressExport(platformconfig.Values{KeySecuritySignalsAddressTruncation: AddressFull}, truncated) {
		t.Fatal("full -> truncated widens")
	}
	if WidensAddressExport(platformconfig.Values{}, map[string]any{KeySecuritySignalsDefaultIdentityMode: "identified"}) {
		t.Fatal("a save without the key widens")
	}
	cfg := securitysignal.DefaultConfig()
	cfg.AddressTruncation = AddressFull
	SetBootDefaults(&cfg)
	if WidensAddressExport(platformconfig.Values{}, full) {
		t.Fatal("saving full over a chart default of full widens")
	}
	// Review finding: a save that leaves the key without a readable value
	// over a chart default of full brings full back, so it widens.
	if !WidensAddressExport(platformconfig.Values{KeySecuritySignalsAddressTruncation: AddressTruncated},
		map[string]any{KeySecuritySignalsAddressTruncation: nil}) {
		t.Fatal("clearing a saved truncated over a chart default of full does not widen")
	}
}
