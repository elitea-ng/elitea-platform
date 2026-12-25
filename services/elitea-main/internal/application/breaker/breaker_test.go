package breaker

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func ptr[T any](v T) *T { return &v }

func outcomes(failed, total int) []string {
	out := make([]string, 0, total)
	for i := range total {
		if i < failed {
			out = append(out, StateFailed)
		} else {
			out = append(out, StateSucceeded)
		}
	}
	return out
}

func TestDefaultSettings(t *testing.T) {
	s := DefaultSettings()
	if !s.Enabled || s.StormLimit != DefaultStormLimit {
		t.Fatalf("enabled=%v storm=%d", s.Enabled, s.StormLimit)
	}
	for tier, want := range map[agentlifecycle.Tier]safety.ResumeRequirement{
		agentlifecycle.TierLow: safety.ResumeAnyAdmin, agentlifecycle.TierMedium: safety.ResumeAnyAdmin,
		agentlifecycle.TierHigh: safety.ResumeGovernanceRole, agentlifecycle.TierCritical: safety.ResumeTwoPerson,
	} {
		got := s.Tier(tier)
		if got.ResumeRequires != want {
			t.Errorf("%s resume = %s, want %s", tier, got.ResumeRequires, want)
		}
		if got.Rules.ErrorRatePercent != 50 || got.Rules.ErrorRateWindowRuns != 20 || got.Rules.ToolFailureStreak != 5 ||
			got.Rules.SpendPerHourUSD != 0 || got.Rules.RunsPerHour != 0 {
			t.Errorf("%s rules = %+v", tier, got.Rules)
		}
	}
}

func TestSettingsFromValues(t *testing.T) {
	s := SettingsFromValues(platformconfig.Values{
		"enabled":                       false,
		"error_rate_window_runs":        float64(10),
		"storm_limit":                   float64(0),
		"high_error_rate_percent":       float64(25),
		"high_spend_per_hour_usd":       12.5,
		"critical_tool_failure_streak":  float64(0),
		"low_runs_per_hour":             float64(300),
		"medium_resume_requires":        "two_person",
		"low_error_rate_percent":        float64(150), // out of range: default kept
		"medium_tool_failure_streak":    "x",          // wrong type: default kept
		"critical_resume_requires":      "anyone",     // unknown: default kept
		"medium_spend_per_hour_usd":     -1.0,         // negative: default kept
		"error_rate_window_runs_ignore": float64(1),
	})
	if s.Enabled || s.StormLimit != 0 {
		t.Fatalf("enabled=%v storm=%d", s.Enabled, s.StormLimit)
	}
	if got := s.Tier(agentlifecycle.TierHigh).Rules; got.ErrorRatePercent != 25 || got.SpendPerHourUSD != 12.5 || got.ErrorRateWindowRuns != 10 {
		t.Errorf("high = %+v", got)
	}
	if got := s.Tier(agentlifecycle.TierCritical); got.Rules.ToolFailureStreak != 0 || got.ResumeRequires != safety.ResumeTwoPerson {
		t.Errorf("critical = %+v", got)
	}
	if got := s.Tier(agentlifecycle.TierLow).Rules; got.RunsPerHour != 300 || got.ErrorRatePercent != 50 {
		t.Errorf("low = %+v", got)
	}
	if got := s.Tier(agentlifecycle.TierMedium); got.ResumeRequires != safety.ResumeTwoPerson || got.Rules.ToolFailureStreak != 5 || got.Rules.SpendPerHourUSD != 0 {
		t.Errorf("medium = %+v", got)
	}
}

func TestValidateValues(t *testing.T) {
	for _, tc := range []struct {
		values map[string]any
		want   string
	}{
		{map[string]any{"enabled": true, "error_rate_window_runs": float64(20), "high_error_rate_percent": float64(0)}, ""},
		{map[string]any{"enabled": "yes"}, `"enabled"`},
		{map[string]any{"error_rate_window_runs": float64(2)}, `"error_rate_window_runs" must be from 5 to 200`},
		{map[string]any{"error_rate_window_runs": 20.5}, "whole number"},
		{map[string]any{"low_error_rate_percent": float64(100)}, `"low_error_rate_percent" must be 0 (off) or from 1 to 99`},
		{map[string]any{"critical_tool_failure_streak": float64(1)}, "critical_tool_failure_streak"},
		{map[string]any{"medium_runs_per_hour": float64(-3)}, "medium_runs_per_hour"},
		{map[string]any{"high_spend_per_hour_usd": "10"}, "high_spend_per_hour_usd"},
		{map[string]any{"high_resume_requires": "owner"}, "high_resume_requires"},
		{map[string]any{"storm_limit": float64(-1)}, "storm_limit"},
	} {
		got := ValidateValues(tc.values)
		if (tc.want == "") != (got == "") || (tc.want != "" && !strings.Contains(got, tc.want)) {
			t.Errorf("ValidateValues(%v) = %q, want %q", tc.values, got, tc.want)
		}
	}
}

func TestOverrideTightenOnly(t *testing.T) {
	tier := DefaultSettings().Tier(agentlifecycle.TierHigh).Rules
	for _, tc := range []struct {
		name  string
		raw   string
		loose []string
		bad   bool
	}{
		{name: "empty", raw: `{}`},
		{name: "null", raw: `null`},
		{name: "tighter", raw: `{"error_rate_percent":30,"error_rate_window_runs":10,"tool_failure_streak":3}`},
		{name: "enable an off rule", raw: `{"spend_per_hour_usd":5,"runs_per_hour":100}`},
		{name: "looser percent", raw: `{"error_rate_percent":80}`, loose: []string{"error_rate_percent"}},
		{name: "turn off", raw: `{"error_rate_percent":0,"tool_failure_streak":0}`, loose: []string{"error_rate_percent", "tool_failure_streak"}},
		{name: "wider window", raw: `{"error_rate_window_runs":50}`, loose: []string{"error_rate_window_runs"}},
		{name: "unknown key", raw: `{"error_rate":30}`, bad: true},
		{name: "out of range", raw: `{"tool_failure_streak":1}`, bad: true},
		{name: "not an object", raw: `[1]`, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			override, err := ParseOverride([]byte(tc.raw))
			if tc.bad {
				if !errors.Is(err, ErrInvalidOverride) {
					t.Fatalf("err = %v, want ErrInvalidOverride", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = CheckOverride(tier, override)
			var loose *LooseningError
			if tc.loose == nil {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if !errors.As(err, &loose) || strings.Join(loose.Fields, ",") != strings.Join(tc.loose, ",") {
				t.Fatalf("err = %v, want loosening of %v", err, tc.loose)
			}
		})
	}
	// Tighter of the two, whichever side moved later.
	got := Effective(Rules{ErrorRatePercent: 50, ErrorRateWindowRuns: 20, ToolFailureStreak: 5, SpendPerHourUSD: 10},
		Override{ErrorRatePercent: ptr(70), SpendPerHourUSD: ptr(4.0), RunsPerHour: ptr(9), ErrorRateWindowRuns: ptr(10)})
	if got.ErrorRatePercent != 50 || got.SpendPerHourUSD != 4 || got.RunsPerHour != 9 || got.ErrorRateWindowRuns != 10 || got.ToolFailureStreak != 5 {
		t.Fatalf("effective = %+v", got)
	}
}

func TestEvaluate(t *testing.T) {
	settings := DefaultSettings()
	high := settings.Tiers[agentlifecycle.TierHigh]
	high.Rules.SpendPerHourUSD, high.Rules.RunsPerHour = 10, 100
	settings.Tiers[agentlifecycle.TierHigh] = high
	key := AgentKey{ProjectID: objectids.ProjectIDFromTestNumber(3), ApplicationID: objectids.ApplicationIDFromTestNumber(9)}

	// Exactly 50 % of 20 is not "more than 50 %".
	if _, ok := Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierLow, Outcomes: outcomes(10, 20)}); ok {
		t.Fatal("10 of 20 tripped")
	}
	// A window that is not full is not judged.
	if _, ok := Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierLow, Outcomes: outcomes(19, 19)}); ok {
		t.Fatal("19 runs tripped")
	}
	trip, ok := Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierLow, Outcomes: outcomes(11, 20)})
	if !ok || trip.Rule != RuleErrorRate || trip.FailedRuns != 11 || trip.WindowRuns != 20 || trip.Observed != 55 ||
		trip.Threshold != 50 || trip.ResumeRequires != safety.ResumeAnyAdmin {
		t.Fatalf("trip = %+v ok=%v", trip, ok)
	}
	if !strings.Contains(trip.Reason(), "11 of the last 20 runs failed (55 %)") {
		t.Errorf("reason = %q", trip.Reason())
	}
	// Suspended: never re-tripped.
	if _, ok := Evaluate(settings, Observation{Key: key, Suspended: true, Outcomes: outcomes(20, 20)}); ok {
		t.Fatal("a suspended agent tripped")
	}
	// The override tightens: 30 % of a 10-run window.
	trip, ok = Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierLow,
		Override: Override{ErrorRatePercent: ptr(30), ErrorRateWindowRuns: ptr(10)}, Outcomes: outcomes(4, 20)})
	if !ok || trip.Rule != RuleErrorRate || trip.WindowRuns != 10 || trip.FailedRuns != 4 {
		t.Fatalf("override trip = %+v ok=%v", trip, ok)
	}
	// Tool streak.
	trip, ok = Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierCritical, ToolStreak: 5, ToolName: "search", ToolExecutionID: "e1"})
	if !ok || trip.Rule != RuleToolFailureStreak || trip.ToolName != "search" || trip.ResumeRequires != safety.ResumeTwoPerson {
		t.Fatalf("tool trip = %+v ok=%v", trip, ok)
	}
	// Spend wins over the others at the high tier (checked first).
	trip, ok = Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierHigh, SpendLastHourUSD: 10.004, RunsLastHour: 500, Outcomes: outcomes(20, 20)})
	if !ok || trip.Rule != RuleSpendPerHour || trip.Observed != 10 || trip.ResumeRequires != safety.ResumeGovernanceRole {
		t.Fatalf("spend trip = %+v ok=%v", trip, ok)
	}
	trip, ok = Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierHigh, RunsLastHour: 101})
	if !ok || trip.Rule != RuleRunsPerHour || trip.WindowSeconds != 3600 {
		t.Fatalf("runs trip = %+v ok=%v", trip, ok)
	}
	reasons := strings.Join(trip.AuditReasons(objectids.V4FromTestNumber[objectids.ObjectID](42)), " ")
	for _, want := range []string{"rule:runs_per_hour", "observed:101", "threshold:100", "suspension:" + objectids.V4FromTestNumber[objectids.ObjectID](42).String(), "tier:high"} {
		if !strings.Contains(reasons, want) {
			t.Errorf("audit reasons %q lack %q", reasons, want)
		}
	}
}

// fakeStore is an in-memory Store.
type fakeStore struct {
	touched      []AgentKey
	observations map[AgentKey]Observation
	spend        map[AgentKey]float64
	spendReads   int
	spendLimits  map[agentlifecycle.Tier]float64
	anyOverride  bool
	overrideAsks int
	observed     []AgentKey
	trips        []Trip
	notified     int
	nextID       uint64
	held         []HeldAgent
	resumed      []objectids.ObjectID
}

func (f *fakeStore) IngestRuns(context.Context, time.Duration) ([]AgentKey, error) {
	return f.touched, nil
}
func (f *fakeStore) SpendOverLimit(_ context.Context, limits map[agentlifecycle.Tier]float64) (map[AgentKey]float64, error) {
	f.spendReads++
	f.spendLimits = limits
	return f.spend, nil
}
func (f *fakeStore) AnySpendOverride(context.Context) (bool, error) {
	f.overrideAsks++
	return f.anyOverride, nil
}
func (f *fakeStore) Observe(_ context.Context, key AgentKey, _ int) (Observation, error) {
	f.observed = append(f.observed, key)
	o := f.observations[key]
	o.Key = key
	return o, nil
}
func (f *fakeStore) Trip(_ context.Context, trip Trip) (safety.Suspension, error) {
	f.trips = append(f.trips, trip)
	f.nextID++
	return safety.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](f.nextID), Source: safety.SourceBreaker}, nil
}
func (f *fakeStore) NotifyTrip(context.Context, Trip, safety.Suspension) (int, error) {
	f.notified++
	return 1, nil
}
func (f *fakeStore) Prune(context.Context, time.Duration) (int64, error) { return 0, nil }
func (f *fakeStore) RecoverableTrips(context.Context) ([]HeldAgent, error) {
	return f.held, nil
}
func (f *fakeStore) ObserveWindow(_ context.Context, key AgentKey, _ int) (Observation, error) {
	o := f.observations[key]
	o.Key = key
	return o, nil
}
func (f *fakeStore) Resume(_ context.Context, id objectids.ObjectID, _ string) error {
	f.resumed = append(f.resumed, id)
	return nil
}

func TestPassTripsNotifiesAndCounts(t *testing.T) {
	failing, healthy := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(10)}, AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(11)}
	store := &fakeStore{
		touched: []AgentKey{failing, healthy},
		observations: map[AgentKey]Observation{
			failing: {Tier: agentlifecycle.TierHigh, Outcomes: outcomes(15, 20)},
			healthy: {Tier: agentlifecycle.TierHigh, Outcomes: outcomes(1, 20)},
		},
	}
	metrics := NewMetrics()
	var notified []objectids.ObjectID
	pass := &Pass{Store: store, Settings: func(context.Context) (Settings, error) { return DefaultSettings(), nil },
		Notify: func(id objectids.ObjectID) { notified = append(notified, id) }, Metrics: metrics}
	summary, err := pass.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if summary.Tripped != 1 || len(store.trips) != 1 || store.trips[0].Key != failing || len(notified) != 1 || store.notified != 1 {
		t.Fatalf("summary %s trips %+v", summary.String(), store.trips)
	}
	if store.spendReads != 0 {
		t.Errorf("spend read with no spend limit")
	}
	if metrics.Trips(RuleErrorRate) != 1 {
		t.Errorf("trips metric = %d", metrics.Trips(RuleErrorRate))
	}
	var text strings.Builder
	if err := metrics.WriteText(&text); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`elitea_breaker_trips_total{rule="error_rate"} 1`,
		`elitea_breaker_trips_total{rule="spend_per_hour"} 0`,
		`elitea_safety_suspensions_active{scope="platform",source="manual"} 0`,
		"elitea_breaker_storms_total 0",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
}

func TestPassDisabledDoesNothing(t *testing.T) {
	store := &fakeStore{touched: []AgentKey{{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(1)}}}
	settings := DefaultSettings()
	settings.Enabled = false
	summary, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }}).Run(t.Context())
	if err != nil || summary.Enabled || summary.Ingested != 0 {
		t.Fatalf("summary %s err %v", summary.String(), err)
	}
}

// More agents failing at once than the storm limit: a dependency, not the
// agents. None is tripped on error_rate; a spend trip still goes through.
func TestPassStormLimit(t *testing.T) {
	settings := DefaultSettings()
	settings.StormLimit = 2
	low := settings.Tiers[agentlifecycle.TierLow]
	low.Rules.SpendPerHourUSD = 1
	settings.Tiers[agentlifecycle.TierLow] = low
	store := &fakeStore{observations: map[AgentKey]Observation{}, spend: map[AgentKey]float64{}}
	for i := range 3 {
		key := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(uint64(20 + i))}
		store.touched = append(store.touched, key)
		store.observations[key] = Observation{Tier: agentlifecycle.TierLow, Outcomes: outcomes(20, 20)}
	}
	spender := AgentKey{objectids.ProjectIDFromTestNumber(2), objectids.ApplicationIDFromTestNumber(30)}
	store.spend[spender] = 5
	store.observations[spender] = Observation{Tier: agentlifecycle.TierLow}
	metrics := NewMetrics()
	summary, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }, Metrics: metrics}).Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !summary.Storm || summary.Tripped != 1 || store.trips[0].Rule != RuleSpendPerHour || metrics.Storms() != 1 {
		t.Fatalf("summary %s trips %+v", summary.String(), store.trips)
	}
}

func TestMetricsActiveGauge(t *testing.T) {
	metrics := NewMetrics()
	metrics.SetActiveSource(func(context.Context) ([]safety.Suspension, error) {
		return []safety.Suspension{
			{Target: safety.Target{Scope: safety.ScopePlatform}, Source: safety.SourceManual},
			{Target: safety.Target{Scope: safety.ScopeAgent}, Source: safety.SourceBreaker},
			{Target: safety.Target{Scope: safety.ScopeAgent}, Source: safety.SourceBreaker},
		}, nil
	})
	var text strings.Builder
	if err := metrics.WriteText(&text); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`elitea_safety_suspensions_active{scope="platform",source="manual"} 1`,
		`elitea_safety_suspensions_active{scope="agent",source="breaker"} 2`,
		`elitea_safety_suspensions_active{scope="project",source="manual"} 0`,
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("exposition lacks %q:\n%s", want, text.String())
		}
	}
	// A failed read keeps the last counts.
	metrics.SetActiveSource(func(context.Context) ([]safety.Suspension, error) { return nil, errors.New("down") })
	text.Reset()
	_ = metrics.WriteText(&text)
	if !strings.Contains(text.String(), `elitea_safety_suspensions_active{scope="platform",source="manual"} 1`) {
		t.Errorf("a failed read reset the gauge")
	}
}

// The spend read: with no tier limit the pass asks whether any override
// sets one, and reads the spend only then; it passes every tier's limit; the
// agents the store answers (over their own limit) are the only candidates
// by spend, and their spend reaches the evaluation.
func TestPassSpendCandidates(t *testing.T) {
	// No tier limit and no override: no spend read, nobody observed.
	store := &fakeStore{spend: map[AgentKey]float64{{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(1)}: 50}}
	if _, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return DefaultSettings(), nil }}).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if store.overrideAsks != 1 || store.spendReads != 0 || len(store.observed) != 0 {
		t.Fatalf("asks %d reads %d observed %v", store.overrideAsks, store.spendReads, store.observed)
	}

	// An override sets a limit: one read for all agents, and only the
	// agent the store answers is observed and tripped.
	over := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(2)}
	store = &fakeStore{anyOverride: true, spend: map[AgentKey]float64{over: 3},
		observations: map[AgentKey]Observation{over: {Tier: agentlifecycle.TierLow, Override: Override{SpendPerHourUSD: ptr(2.0)}}}}
	summary, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return DefaultSettings(), nil }}).Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if store.spendReads != 1 || len(store.observed) != 1 || store.observed[0] != over || summary.Tripped != 1 ||
		store.trips[0].Rule != RuleSpendPerHour || store.trips[0].Observed != 3 {
		t.Fatalf("summary %s observed %v trips %+v", summary.String(), store.observed, store.trips)
	}

	// A tier limit: no override question, and the store gets each tier's
	// limit.
	settings := DefaultSettings()
	high := settings.Tiers[agentlifecycle.TierHigh]
	high.Rules.SpendPerHourUSD = 7
	settings.Tiers[agentlifecycle.TierHigh] = high
	store = &fakeStore{spend: map[AgentKey]float64{}}
	if _, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }}).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if store.overrideAsks != 0 || store.spendReads != 1 || store.spendLimits[agentlifecycle.TierHigh] != 7 ||
		store.spendLimits[agentlifecycle.TierLow] != 0 || len(store.spendLimits) != len(agentlifecycle.Tiers) {
		t.Fatalf("asks %d reads %d limits %v", store.overrideAsks, store.spendReads, store.spendLimits)
	}
}

// A suspension whose window, without the platform's refusals, no longer
// trips is lifted by the pass; one that still trips stays (#2152).
func TestPassResumesAnAgentWhoseWindowNoLongerTrips(t *testing.T) {
	cleared, stillBad := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(20)}, AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(21)}
	store := &fakeStore{
		held: []HeldAgent{{Key: cleared, SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](7), Rule: RuleErrorRate}, {Key: stillBad, SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](8), Rule: RuleErrorRate}},
		observations: map[AgentKey]Observation{
			// Two runs are left once the refusals are out: under the window.
			cleared:  {Suspended: true, Outcomes: []string{StateFailed, StateSucceeded}},
			stillBad: {Suspended: true, Outcomes: failedOutcomes(20)},
		},
	}
	var notified []objectids.ObjectID
	pass := &Pass{Store: store, Settings: func(context.Context) (Settings, error) { return DefaultSettings(), nil },
		Notify: func(id objectids.ObjectID) { notified = append(notified, id) }}
	summary, err := pass.Run(t.Context())
	if err != nil || summary.Recovered != 1 {
		t.Fatalf("summary = %s, %v", summary.String(), err)
	}
	if len(store.resumed) != 1 || store.resumed[0] != objectids.V4FromTestNumber[objectids.ObjectID](7) || len(notified) != 1 || notified[0] != objectids.V4FromTestNumber[objectids.ObjectID](7) {
		t.Fatalf("resumed = %v, notified = %v, want only suspension 7", store.resumed, notified)
	}
}

func failedOutcomes(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = StateFailed
	}
	return out
}

// blockedRuns is a window of total succeeded runs whose first blocked a
// guardrail blocked.
func blockedRuns(blocked, total int) ([]string, []bool) {
	states := make([]string, total)
	flags := make([]bool, total)
	for i := range total {
		states[i] = StateSucceeded
		flags[i] = i < blocked
	}
	return states, flags
}

func withBlockRate(percent int, tiers ...agentlifecycle.Tier) Settings {
	settings := DefaultSettings()
	for _, tier := range tiers {
		current := settings.Tiers[tier]
		current.Rules.GuardrailBlockRatePercent = percent
		settings.Tiers[tier] = current
	}
	return settings
}

// The fifth rule (ADR-0058 E3.10): more than P % of a full window blocked
// trips; exactly P %, or a window that is not full, does not.
func TestEvaluateGuardrailBlockRate(t *testing.T) {
	settings := withBlockRate(50, agentlifecycle.TierHigh)
	key := AgentKey{ProjectID: objectids.ProjectIDFromTestNumber(3), ApplicationID: objectids.ApplicationIDFromTestNumber(9)}
	at := func(blocked, total int) (Trip, bool) {
		states, flags := blockedRuns(blocked, total)
		return Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierHigh, Outcomes: states, Blocked: flags})
	}
	if trip, ok := at(10, 20); ok {
		t.Fatalf("exactly 50 %% of 20 tripped: %+v", trip)
	}
	if trip, ok := at(19, 19); ok {
		t.Fatalf("a window that is not full tripped: %+v", trip)
	}
	trip, ok := at(11, 20)
	if !ok || trip.Rule != RuleGuardrailBlockRate || trip.BlockedRuns != 11 || trip.WindowRuns != 20 ||
		trip.Observed != 55 || trip.Threshold != 50 || trip.Unit != UnitPercent || trip.ResumeRequires != safety.ResumeGovernanceRole {
		t.Fatalf("trip = %+v ok=%v", trip, ok)
	}
	if !strings.Contains(trip.Reason(), "a guardrail blocked 11 of the last 20 runs (55 %)") {
		t.Errorf("reason = %q", trip.Reason())
	}
	detail := trip.Detail()
	if detail["rule"] != "guardrail_block_rate" || detail["observed"] != 55.0 || detail["threshold"] != 50.0 ||
		detail["unit"] != UnitPercent || detail["window_runs"] != 20 || detail["blocked_runs"] != 11 {
		t.Errorf("detail = %v", detail)
	}
	if _, hasFailed := detail["failed_runs"]; hasFailed {
		t.Errorf("a block-rate detail names failed runs: %v", detail)
	}
	reasons := strings.Join(trip.AuditReasons(objectids.V4FromTestNumber[objectids.ObjectID](5)), " ")
	for _, want := range []string{"rule:guardrail_block_rate", "observed:55", "threshold:50", "window_runs:20", "blocked_runs:11"} {
		if !strings.Contains(reasons, want) {
			t.Errorf("audit reasons %q lack %q", reasons, want)
		}
	}
	// Failed runs are not blocked runs: the error rate stays the error
	// rate's, checked first.
	states, flags := blockedRuns(20, 20)
	for i := range 11 {
		states[i] = StateFailed
	}
	trip, ok = Evaluate(settings, Observation{Key: key, Tier: agentlifecycle.TierHigh, Outcomes: states, Blocked: flags})
	if !ok || trip.Rule != RuleErrorRate {
		t.Fatalf("trip = %+v, want error_rate first", trip)
	}
}

// A tier with no value never trips, and the default settings trip no agent
// whose every run was blocked.
func TestGuardrailBlockRateOffByDefault(t *testing.T) {
	states, flags := blockedRuns(20, 20)
	for _, tier := range agentlifecycle.Tiers {
		if got := DefaultSettings().Tier(tier).Rules.GuardrailBlockRatePercent; got != 0 {
			t.Errorf("%s default block rate = %d, want 0 (off)", tier, got)
		}
		if trip, ok := Evaluate(DefaultSettings(), Observation{Tier: tier, Outcomes: states, Blocked: flags}); ok {
			t.Errorf("%s: the default settings tripped %+v", tier, trip)
		}
	}
	// Set on the high tier only: the low tier has no value.
	settings := withBlockRate(10, agentlifecycle.TierHigh)
	if trip, ok := Evaluate(settings, Observation{Tier: agentlifecycle.TierLow, Outcomes: states, Blocked: flags}); ok {
		t.Fatalf("a tier with no value tripped %+v", trip)
	}
	// The stored section with no key is the default too.
	if got := SettingsFromValues(platformconfig.Values{}).Tier(agentlifecycle.TierCritical).Rules.GuardrailBlockRatePercent; got != 0 {
		t.Fatalf("an empty section gave block rate %d", got)
	}
}

func TestGuardrailBlockRateValues(t *testing.T) {
	for _, tc := range []struct {
		values map[string]any
		want   string
	}{
		{map[string]any{"high_guardrail_block_rate_percent": float64(0)}, ""},
		{map[string]any{"high_guardrail_block_rate_percent": float64(40)}, ""},
		{map[string]any{"low_guardrail_block_rate_percent": 12.5}, "whole number"},
		{map[string]any{"low_guardrail_block_rate_percent": "40"}, "whole number"},
		{map[string]any{"medium_guardrail_block_rate_percent": float64(100)}, `"medium_guardrail_block_rate_percent" must be 0 (off) or from 1 to 99`},
		{map[string]any{"critical_guardrail_block_rate_percent": float64(-1)}, "critical_guardrail_block_rate_percent"},
	} {
		got := ValidateValues(tc.values)
		if (tc.want == "") != (got == "") || (tc.want != "" && !strings.Contains(got, tc.want)) {
			t.Errorf("ValidateValues(%v) = %q, want %q", tc.values, got, tc.want)
		}
	}
	s := SettingsFromValues(platformconfig.Values{
		"high_guardrail_block_rate_percent":     float64(30),
		"low_guardrail_block_rate_percent":      float64(100), // out of range: default kept
		"medium_guardrail_block_rate_percent":   12.5,         // not whole: default kept
		"critical_guardrail_block_rate_percent": "20",         // wrong type: default kept
	})
	if got := s.Tier(agentlifecycle.TierHigh).Rules.GuardrailBlockRatePercent; got != 30 {
		t.Errorf("high = %d, want 30", got)
	}
	for _, tier := range []agentlifecycle.Tier{agentlifecycle.TierLow, agentlifecycle.TierMedium, agentlifecycle.TierCritical} {
		if got := s.Tier(tier).Rules.GuardrailBlockRatePercent; got != 0 {
			t.Errorf("%s = %d, want the default 0 for a bad stored value", tier, got)
		}
	}
}

// One bad guardrail row can block every agent: more agents over the block
// rate than the storm limit trip none and count a storm.
func TestPassStormLimitCoversGuardrailBlockRate(t *testing.T) {
	settings := withBlockRate(50, agentlifecycle.TierLow)
	settings.StormLimit = 2
	store := &fakeStore{observations: map[AgentKey]Observation{}}
	states, flags := blockedRuns(20, 20)
	for i := range 3 {
		key := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(uint64(40 + i))}
		store.touched = append(store.touched, key)
		store.observations[key] = Observation{Tier: agentlifecycle.TierLow, Outcomes: states, Blocked: flags}
	}
	metrics := NewMetrics()
	summary, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }, Metrics: metrics}).Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !summary.Storm || summary.Tripped != 0 || len(store.trips) != 0 || metrics.Storms() != 1 {
		t.Fatalf("summary %s trips %+v", summary.String(), store.trips)
	}
	// Under the limit, each trips with source breaker and the rule name.
	settings.StormLimit = 5
	store.trips = nil
	summary, err = (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }, Metrics: NewMetrics()}).Run(t.Context())
	if err != nil || summary.Tripped != 3 {
		t.Fatalf("summary %s err %v", summary.String(), err)
	}
	for _, trip := range store.trips {
		if trip.Rule != RuleGuardrailBlockRate {
			t.Fatalf("trip %+v, want guardrail_block_rate", trip)
		}
	}
}

// A block-rate suspension is never lifted by the recovery pass, even when
// its window no longer trips; an error_rate one whose window now trips the
// block rate stays too.
func TestRecoveryNeverResumesABlockRateSuspension(t *testing.T) {
	blockRate, errorRateNowBlocked := AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(50)}, AgentKey{objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(51)}
	states, flags := blockedRuns(20, 20)
	store := &fakeStore{
		held: []HeldAgent{
			{Key: blockRate, SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](30), Rule: RuleGuardrailBlockRate},
			{Key: errorRateNowBlocked, SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](31), Rule: RuleErrorRate},
		},
		observations: map[AgentKey]Observation{
			blockRate:           {Suspended: true, Outcomes: []string{StateSucceeded}},
			errorRateNowBlocked: {Suspended: true, Outcomes: states, Blocked: flags},
		},
	}
	settings := withBlockRate(50, agentlifecycle.TierLow)
	summary, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }}).Run(t.Context())
	if err != nil || summary.Recovered != 0 || len(store.resumed) != 0 {
		t.Fatalf("summary %s resumed %v err %v", summary.String(), store.resumed, err)
	}
}

// blockedReaderStore records what each pass told it about reading blocks.
type blockedReaderStore struct {
	*fakeStore
	told []bool
}

func (s *blockedReaderStore) ReadBlocked(on bool) { s.told = append(s.told, on) }

// The store reads guardrail blocks only in a pass where some tier sets the
// rule: an install that leaves it off reads no verdicts.
func TestPassReadsBlocksOnlyWhenTheRuleIsOn(t *testing.T) {
	store := &blockedReaderStore{fakeStore: &fakeStore{observations: map[AgentKey]Observation{}}}
	for _, settings := range []Settings{DefaultSettings(), withBlockRate(30, agentlifecycle.TierMedium)} {
		if _, err := (&Pass{Store: store, Settings: func(context.Context) (Settings, error) { return settings, nil }}).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.told) != 2 || store.told[0] || !store.told[1] {
		t.Fatalf("told %v, want [false true]", store.told)
	}
	if DefaultSettings().GuardrailBlockRateOn() {
		t.Fatal("the default settings turn the rule on")
	}
}
