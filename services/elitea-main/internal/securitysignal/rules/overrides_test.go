package rules_test

// Unit tests of the rule overrides (ADR-0058 E5.13a, issue 2415): the
// bounds, the detection-weakening change kinds, the reasons of the audit
// event and the in-memory cache. No database.

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func TestCheckOverrideRefusesValuesOutsideTheBounds(t *testing.T) {
	plain := fixture("derived.fixture_bounds")
	spray := rules.AuthnSpray()
	zero, over, ok := 0, rules.MaxThreshold+1, 7
	tooShort, tooLong, fraction := 30*time.Second, rules.MaxWindow+time.Hour, 90*time.Second+time.Millisecond
	fits, notDividing := time.Hour, 11*time.Minute
	unknown := securitysignal.Confidence("certain")
	low, huge := 0.5, 101.0
	two := 2.0
	for _, tc := range []struct {
		name string
		rule rules.Rule
		o    rules.Override
		bad  bool
	}{
		{"threshold below 1", plain, rules.Override{Threshold: &zero}, true},
		{"threshold above the maximum", plain, rules.Override{Threshold: &over}, true},
		{"threshold in bounds", plain, rules.Override{Threshold: &ok}, false},
		{"window under a minute", plain, rules.Override{Window: &tooShort}, true},
		{"window over the longest counter window", plain, rules.Override{Window: &tooLong}, true},
		{"window not whole seconds", plain, rules.Override{Window: &fraction}, true},
		{"window in bounds", plain, rules.Override{Window: &fits}, false},
		{"baseline window that does not divide the period", spray, rules.Override{Window: &notDividing}, true},
		{"baseline window that divides the period", spray, rules.Override{Window: &fits}, false},
		{"unknown confidence", plain, rules.Override{MinConfidence: &unknown}, true},
		{"multiple on a rule without a baseline", plain, rules.Override{Multiple: &two}, true},
		{"multiple below 1", spray, rules.Override{Multiple: &low}, true},
		{"multiple above 100", spray, rules.Override{Multiple: &huge}, true},
		{"multiple in bounds", spray, rules.Override{Multiple: &two}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := rules.CheckOverride(tc.rule, tc.o)
			if tc.bad != (err != nil) {
				t.Fatalf("err = %v, want refused %v", err, tc.bad)
			}
			if tc.bad && !errors.Is(err, rules.ErrOverrideOutOfBounds) {
				t.Fatalf("err = %v, want ErrOverrideOutOfBounds", err)
			}
		})
	}
}

// A value outside the bounds that reached the table by hand is ignored at
// load: the default stays in effect.
func TestEffectiveSettingsIgnoresAValueOutsideTheBounds(t *testing.T) {
	r := fixture("derived.fixture_ignored")
	zero := 0
	short := time.Second
	var ignored []string
	s := rules.EffectiveSettings(r, rules.Override{Threshold: &zero, Window: &short}, func(field, _ string) {
		ignored = append(ignored, field)
	})
	if s.Threshold != r.Threshold || s.Window != r.Window || !s.Enabled {
		t.Fatalf("settings %+v, want the defaults", s)
	}
	if !slices.Equal(ignored, []string{"threshold", "window"}) {
		t.Fatalf("ignored %v", ignored)
	}
}

func TestWeakeningChanges(t *testing.T) {
	base := rules.Settings{Threshold: 5, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true, Multiple: 3}
	with := func(f func(*rules.Settings)) rules.Settings {
		s := base
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name  string
		after rules.Settings
		want  []string
	}{
		{"no change", base, nil},
		{"threshold raised", with(func(s *rules.Settings) { s.Threshold = 9 }), []string{securitysignal.ChangeRuleThresholdRaised}},
		{"window shortened", with(func(s *rules.Settings) { s.Window = 10 * time.Minute }), []string{securitysignal.ChangeRuleThresholdRaised}},
		{"multiple raised", with(func(s *rules.Settings) { s.Multiple = 5 }), []string{securitysignal.ChangeRuleThresholdRaised}},
		{"confidence raised", with(func(s *rules.Settings) { s.MinConfidence = securitysignal.ConfidenceHigh }), []string{securitysignal.ChangeRuleConfidenceRaised}},
		{"disabled", with(func(s *rules.Settings) { s.Enabled = false }), []string{securitysignal.ChangeRuleDisabled}},
		{"threshold lowered", with(func(s *rules.Settings) { s.Threshold = 2 }), nil},
		{"window widened", with(func(s *rules.Settings) { s.Window = 2 * time.Hour }), nil},
		{"confidence lowered", with(func(s *rules.Settings) { s.MinConfidence = securitysignal.ConfidenceLow }), nil},
		{"disabled and raised", with(func(s *rules.Settings) { s.Enabled = false; s.Threshold = 6 }),
			[]string{securitysignal.ChangeRuleDisabled, securitysignal.ChangeRuleThresholdRaised}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rules.WeakeningChanges(base, tc.after); !slices.Equal(got, tc.want) {
				t.Fatalf("WeakeningChanges = %v, want %v", got, tc.want)
			}
		})
	}
	// Enabling raises none.
	if got := rules.WeakeningChanges(with(func(s *rules.Settings) { s.Enabled = false }), base); len(got) != 0 {
		t.Fatalf("enabling raised %v", got)
	}
}

func TestRuleChangeReasonsNameTheRuleAndTheChangedSettings(t *testing.T) {
	before := rules.Settings{Threshold: 5, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true}
	after := before
	after.Threshold, after.Window = 8, 10*time.Minute
	got := rules.RuleChangeReasons("derived.repeated_prompt_attack", rules.RuleChange{Before: before, After: after})
	want := []string{"rule:derived.repeated_prompt_attack", "threshold:8", "window_seconds:600"}
	if !slices.Equal(got, want) {
		t.Fatalf("reasons %v, want %v", got, want)
	}
	if got := rules.RuleChangeReasons("derived.repeated_prompt_attack", rules.RuleChange{Before: before, After: before}); !slices.Contains(got, "no_change") {
		t.Fatalf("reasons of no change %v", got)
	}
}

// Binding, unbinding or re-bounding a rule's responses is a change the
// audit event names (E5.14): it arms or disarms a restriction of people.
func TestRuleChangeReasonsNameTheResponseBindings(t *testing.T) {
	s := rules.Settings{Threshold: 5, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true}
	rpm, longer := int64(9), int64(7200)
	bound := rules.Responses{rules.ResponseThrottleUser: {}, rules.ResponseRequireApproval: {}}
	for name, test := range map[string]struct {
		before, after rules.Responses
		want          []string
	}{
		"bind":            {nil, bound, []string{"rule:derived.x", "responses:throttle_user.require_approval"}},
		"unbind":          {bound, rules.Responses{}, []string{"rule:derived.x", "responses:none"}},
		"move the bounds": {rules.Responses{rules.ResponseThrottleUser: {}}, rules.Responses{rules.ResponseThrottleUser: {RequestsPerMin: &rpm}}, []string{"rule:derived.x", "responses:throttle_user"}},
		"move the length": {rules.Responses{rules.ResponseRequireApproval: {}}, rules.Responses{rules.ResponseRequireApproval: {DurationSeconds: &longer}}, []string{"rule:derived.x", "responses:require_approval"}},
		"nil and empty":   {nil, rules.Responses{}, []string{"rule:derived.x", "no_change"}},
	} {
		got := rules.RuleChangeReasons("derived.x", rules.RuleChange{Before: s, After: s, BeforeResponses: test.before, AfterResponses: test.after})
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: reasons %v, want %v", name, got, test.want)
		}
	}
}

func TestOverrideCacheAnswersFromMemory(t *testing.T) {
	c := rules.NewOverrideCache(rules.OverrideCacheConfig{})
	if _, ok := c.RuleOverride("derived.fixture"); ok {
		t.Fatal("an empty cache answered an override")
	}
	threshold := 9
	window := int64(600)
	c.Set(map[string]rules.StoredOverride{"derived.fixture": {RuleID: "derived.fixture", Enabled: false, Threshold: &threshold, WindowSeconds: &window}})
	o, ok := c.RuleOverride("derived.fixture")
	if !ok || o.Enabled == nil || *o.Enabled || o.Threshold == nil || *o.Threshold != 9 || o.Window == nil || *o.Window != 10*time.Minute {
		t.Fatalf("override %+v ok=%v", o, ok)
	}
	// Without a pool there is nothing to read: Reload keeps the copy.
	if err := c.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Stored("derived.fixture"); !ok {
		t.Fatal("Reload without a pool dropped the copy")
	}
}

// A rule that #2578 registered on Default (derived.admin_membership_spread)
// is listed by an evaluator over Default, and tunable.
func TestTheMembershipSpreadRuleIsListedAndTunable(t *testing.T) {
	r := rules.MembershipSpread()
	ten := 10
	if err := rules.CheckOverride(r, rules.Override{Threshold: &ten}); err != nil {
		t.Fatalf("the rule cannot be tuned: %v", err)
	}
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ev.Rule(securitysignal.TypeAdminMembershipSpread); !ok {
		t.Fatal("derived.admin_membership_spread is not listed by the platform evaluator")
	}
}
