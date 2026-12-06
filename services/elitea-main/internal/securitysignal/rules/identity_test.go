package rules_test

// Unit tests of the identity rules (#2367) and the evaluator features they
// use: the baseline threshold, the rule checks of a baseline, the client
// key trust switch and its posture, the prefix group. No database.

import (
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func TestTheSprayThresholdIsTheFloorOrAboveTheMultipleOfTheBaseline(t *testing.T) {
	for _, c := range []struct {
		floor    int
		multiple float64
		baseline float64
		want     int
	}{
		{20, 3, 0, 20},                          // the first week: no history, the floor
		{20, 3, 6.6, 20},                        // 19.8: still the floor
		{20, 3, 6.7, 21},                        // 20.1: above it
		{20, 3, 10, 31},                         // more than 30
		{20, 1, 25, 26},                         // the multiple is tunable
		{20, 100, 1e12, rules.MaxThreshold + 1}, // bounded
	} {
		if got := rules.ThresholdOverBaseline(c.floor, c.multiple, c.baseline); got != c.want {
			t.Errorf("floor %d multiple %g baseline %g: %d, want %d", c.floor, c.multiple, c.baseline, got, c.want)
		}
	}
}

func TestABaselineRuleIsChecked(t *testing.T) {
	base := rules.AuthnSpray()
	base.ID = "derived.test_baseline"
	for name, b := range map[string]*rules.Baseline{
		"a multiple below 1":                  {Multiple: 0.5, Period: 7 * 24 * time.Hour},
		"a multiple above 100":                {Multiple: 101, Period: 7 * 24 * time.Hour},
		"a period past the longest":           {Multiple: 3, Period: 8 * 24 * time.Hour},
		"a period that is no window multiple": {Multiple: 3, Period: 7*24*time.Hour + time.Minute},
	} {
		r := base
		r.Baseline = b
		if err := rules.NewSet().Register(r); err == nil {
			t.Errorf("%s was registered", name)
		}
	}
}

func TestTheIdentityRulesAreRegisteredWithTheirDefaults(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]rules.Settings{
		securitysignal.TypeAuthnBurst: {Threshold: 10, Window: 5 * time.Minute, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true},
		securitysignal.TypeAuthnSpray: {Threshold: 20, Window: 10 * time.Minute, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true, Multiple: 3},
		securitysignal.TypeAuthzProbe: {Threshold: 3, Window: 10 * time.Minute, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true},
	}
	for _, l := range ev.Rules() {
		if w, ok := want[l.ID]; ok {
			if l.Default != w || l.Effective != w {
				t.Errorf("%s: default %+v effective %+v, want %+v", l.ID, l.Default, l.Effective, w)
			}
			delete(want, l.ID)
		}
	}
	if len(want) != 0 {
		t.Fatalf("not registered: %v", want)
	}
}

func TestAMultipleOutOfBoundsIsIgnored(t *testing.T) {
	bad := 0.5
	ev, err := rules.New(rules.Config{Overrides: staticOverrides{securitysignal.TypeAuthnSpray: {Multiple: &bad}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ev.Rules() {
		if l.ID == securitysignal.TypeAuthnSpray && l.Effective.Multiple != rules.AuthnSprayMultiple {
			t.Fatalf("multiple %g, want the default", l.Effective.Multiple)
		}
	}
}

func TestThePostureNamesTheClientKeyedRulesWhileKeysAreNotTrusted(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	p := ev.Posture()
	if len(p) != 1 || p[0].Reason != rules.PostureClientKeyedRulesOff ||
		!slices.Equal(p[0].Rules, []string{securitysignal.TypeAuthnBurst}) || p[0].Message == "" {
		t.Fatalf("posture %+v", p)
	}
	ev.SetClientKeysTrusted(true)
	if p := ev.Posture(); len(p) != 0 || !ev.ClientKeysTrusted() {
		t.Fatalf("posture %+v with trusted keys", p)
	}
	off := false
	ev, err = rules.New(rules.Config{Overrides: staticOverrides{securitysignal.TypeAuthnBurst: {Enabled: &off}}})
	if err != nil {
		t.Fatal(err)
	}
	if p := ev.Posture(); len(p) != 0 {
		t.Fatalf("a disabled rule is in the posture: %+v", p)
	}
	trusted, err := rules.New(rules.Config{ClientKeysTrusted: true})
	if err != nil || len(trusted.Posture()) != 0 {
		t.Fatalf("Config.ClientKeysTrusted not applied: %v", err)
	}
}

func TestTheClientPrefixGroupNeedsItsDigest(t *testing.T) {
	e := securitysignal.Entry{ClientKeyDigest: "k"}
	if _, ok := rules.ByClientPrefix(e); ok || rules.ClientKeyIsPrefix(e) {
		t.Fatal("a prefix group without a prefix digest")
	}
	e.ClientKeyPrefixDigest = "p"
	k, ok := rules.ByClientPrefix(e)
	if !ok || k.Kinds() != "client_prefix" || rules.ClientKeyIsPrefix(e) {
		t.Fatalf("prefix group %v %v", k, ok)
	}
	e.ClientKeyPrefixDigest = "k"
	if !rules.ClientKeyIsPrefix(e) {
		t.Fatal("a key that is its prefix")
	}
}
