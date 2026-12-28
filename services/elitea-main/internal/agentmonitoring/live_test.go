package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"
)

type fakeEvals struct {
	dataset  string
	srcErr   error
	startErr error
	started  []LiveStart
	outcome  EvalOutcome
}

func (e *fakeEvals) Source(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID, []string) (string, error) {
	return e.dataset, e.srcErr
}
func (e *fakeEvals) Start(_ context.Context, s LiveStart) (string, error) {
	e.started = append(e.started, s)
	return "55", e.startErr
}
func (e *fakeEvals) Outcome(context.Context, objectids.ProjectID, string) (EvalOutcome, error) {
	return e.outcome, nil
}

type fakeLiveStore struct {
	rows     []NewLiveRun
	inFlight bool
	linked   []string
	pending  []PendingLive
	previous *float64
	ends     []RunEnd
	// finishErr makes the finish of a run id fail.
	finishErr map[objectids.ObjectID]error
}

func (s *fakeLiveStore) StartLive(_ context.Context, r NewLiveRun) (objectids.ObjectID, error) {
	if s.inFlight {
		return objectids.ObjectID{}, ErrRunInProgress
	}
	s.rows = append(s.rows, r)
	return objectids.ObjectIDFromTestNumber(uint64(len(s.rows))), nil
}
func (s *fakeLiveStore) Link(_ context.Context, _ objectids.ProjectID, _ objectids.ObjectID, e string) error {
	s.linked = append(s.linked, e)
	return nil
}
func (s *fakeLiveStore) Pending(context.Context, objectids.ProjectID) ([]PendingLive, error) {
	return s.pending, nil
}
func (s *fakeLiveStore) PreviousHeadline(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (*float64, error) {
	return s.previous, nil
}
func (s *fakeLiveStore) FinishRun(_ context.Context, _ objectids.ProjectID, id objectids.ObjectID, end RunEnd) error {
	if err := s.finishErr[id]; err != nil {
		return err
	}
	s.ends = append(s.ends, end)
	return nil
}

func newLive(t *testing.T) (*LiveRunner, *fakeLiveStore, *fakeEvals, *fakePlanner) {
	t.Helper()
	gate, err := NewGate(onSettings(), &stubConsents{})
	if err != nil {
		t.Fatal(err)
	}
	store, evals := &fakeLiveStore{}, &fakeEvals{dataset: "12"}
	planner := &fakePlanner{plan: Plan{VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Dimensions: runRequest(ModeLive, TriggerScheduled).Dimensions}}
	live, err := NewLiveRunner(gate, store, evals, planner)
	if err != nil {
		t.Fatal(err)
	}
	live.now = func() time.Time { return testNow }
	return live, store, evals, planner
}

func TestALiveRunStartsAnOrdinaryEvaluationRunLinkedToAMonitoringRun(t *testing.T) {
	live, store, evals, _ := newLive(t)
	started, err := live.StartLive(t.Context(), runRequest(ModeHybrid, TriggerScheduled), ReasonConsentMissing)
	if err != nil || !started {
		t.Fatalf("started = %v err = %v", started, err)
	}
	if len(store.rows) != 1 || store.rows[0].Fallback != "live" || store.rows[0].Reason != ReasonConsentMissing || store.rows[0].Mode != ModeHybrid {
		t.Fatalf("rows = %+v", store.rows)
	}
	if len(evals.started) != 1 || evals.started[0].EvalRunID != objectids.ObjectIDFromTestNumber(1) || evals.started[0].DatasetID != "12" ||
		evals.started[0].Actor != objectids.UserIDFromTestNumber(7) || strings.Join(evals.started[0].DimensionIDs, ",") != objectids.ObjectIDFromTestNumber(1).String() {
		t.Fatalf("evaluation start = %+v", evals.started)
	}
	if len(store.linked) != 1 || store.linked[0] != "55" {
		t.Fatalf("linked = %v", store.linked)
	}
	// A pure Live run records no fallback.
	live2, store2, _, _ := newLive(t)
	if _, err := live2.StartLive(t.Context(), runRequest(ModeLive, TriggerScheduled), ""); err != nil || store2.rows[0].Fallback != "" {
		t.Fatalf("rows = %+v err = %v", store2.rows, err)
	}
}

func TestNoLiveSourceStartsNothingAndARunningAgentIsNotStartedTwice(t *testing.T) {
	live, store, evals, _ := newLive(t)
	evals.srcErr = ErrNoLiveSource
	if started, err := live.StartLive(t.Context(), runRequest(ModeLive, TriggerScheduled), ""); started || err != nil || len(store.rows) != 0 {
		t.Fatalf("started = %v err = %v rows = %d", started, err, len(store.rows))
	}
	evals.srcErr = nil
	store.inFlight = true
	if started, err := live.StartLive(t.Context(), runRequest(ModeLive, TriggerScheduled), ""); !started || err != nil || len(evals.started) != 0 {
		t.Fatalf("started = %v err = %v evaluation starts = %d", started, err, len(evals.started))
	}
}

func TestALiveStartThatFailsEndsItsRunWithACode(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		code string
	}{"budget": {ErrBudgetExhausted, ErrorBudgetExhausted}, "other": {errors.New("boom"), ErrorLiveStartFailed}} {
		t.Run(name, func(t *testing.T) {
			live, store, evals, _ := newLive(t)
			evals.startErr = c.err
			if _, err := live.StartLive(t.Context(), runRequest(ModeLive, TriggerScheduled), ""); err != nil {
				t.Fatal(err)
			}
			if len(store.ends) != 1 || store.ends[0].Status != RunErrored || store.ends[0].ErrorCode != c.code || len(store.linked) != 0 {
				t.Fatalf("ends = %+v linked = %v", store.ends, store.linked)
			}
		})
	}
}

// The status rule of A1.6 holds for a Live run: Failed under a target, Warning on
// a fall of ten points with every target met, Passed otherwise; a run that
// scored nothing has no outcome.
func TestALiveRunIsSettledWithTheStatusRule(t *testing.T) {
	prev := 90.0
	cases := []struct {
		name     string
		means    map[objectids.ObjectID]float64
		previous *float64
		outcome  string
		status   string
	}{
		{"failed", map[objectids.ObjectID]float64{objectids.ObjectIDFromTestNumber(1): 60}, nil, OutcomeFailed, RunFinished},
		{"passed", map[objectids.ObjectID]float64{objectids.ObjectIDFromTestNumber(1): 80}, nil, OutcomePassed, RunFinished},
		{"warning", map[objectids.ObjectID]float64{objectids.ObjectIDFromTestNumber(1): 78}, &prev, OutcomeWarning, RunFinished},
		{"unscored", map[objectids.ObjectID]float64{objectids.ObjectIDFromTestNumber(9): 80}, nil, "", RunErrored},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			live, store, evals, _ := newLive(t)
			store.pending = []PendingLive{{ID: objectids.ObjectIDFromTestNumber(4), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeLive, EvalRunID: "55", StartedAt: testNow}}
			store.previous = c.previous
			evals.outcome = EvalOutcome{Terminal: true, Means: c.means}
			if _, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil {
				t.Fatal(err)
			}
			if len(store.ends) != 1 || store.ends[0].Outcome != c.outcome || store.ends[0].Status != c.status {
				t.Fatalf("ends = %+v", store.ends)
			}
		})
	}
}

func TestALiveRunThatIsNotOverIsLeftAloneUntilItTimesOut(t *testing.T) {
	live, store, evals, _ := newLive(t)
	store.pending = []PendingLive{{ID: objectids.ObjectIDFromTestNumber(4), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeLive, EvalRunID: "55", StartedAt: testNow.Add(-time.Hour)}}
	if n, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil || n != 0 || len(store.ends) != 0 {
		t.Fatalf("settled %d err = %v", n, err)
	}
	store.pending[0].StartedAt = testNow.Add(-LiveTimeout - time.Minute)
	if _, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil || len(store.ends) != 1 || store.ends[0].ErrorCode != ErrorLiveTimedOut {
		t.Fatalf("ends = %+v err = %v", store.ends, err)
	}
	// An evaluation run that errored ends the run errored.
	store.ends = nil
	store.pending[0].StartedAt = testNow
	evals.outcome = EvalOutcome{Terminal: true, Failed: true}
	if _, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil || len(store.ends) != 1 || store.ends[0].ErrorCode != ErrorLiveRunFailed {
		t.Fatalf("ends = %+v err = %v", store.ends, err)
	}
}

// Two servers settling one run: the second finds it ended and goes on with the
// others. A plan that cannot be read is tried again, never written as a failed run.
func TestASettleThatLostTheRaceGoesOnAndAFailedPlanReadIsRetried(t *testing.T) {
	live, store, evals, planner := newLive(t)
	store.pending = []PendingLive{
		{ID: objectids.ObjectIDFromTestNumber(4), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeLive, EvalRunID: "55", StartedAt: testNow},
		{ID: objectids.ObjectIDFromTestNumber(5), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeLive, EvalRunID: "56", StartedAt: testNow},
	}
	evals.outcome = EvalOutcome{Terminal: true, Means: map[objectids.ObjectID]float64{objectids.ObjectIDFromTestNumber(1): 80}}
	store.finishErr = map[objectids.ObjectID]error{objectids.ObjectIDFromTestNumber(4): ErrRunNotRunning}
	n, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || n != 1 || len(store.ends) != 1 {
		t.Fatalf("settled %d err = %v ends = %+v", n, err, store.ends)
	}
	store.ends, store.finishErr = nil, nil
	planner.err = errors.New("db down")
	if _, err := live.Settle(t.Context(), objectids.ProjectIDFromTestNumber(1)); err == nil || len(store.ends) != 0 {
		t.Fatalf("a failed plan read ended a run: err = %v ends = %+v", err, store.ends)
	}
}

func TestProbesAreValidatedAndTheHealthCasesPutProbesFirst(t *testing.T) {
	for name, raw := range map[string]any{
		"not a list": "x", "empty": []any{}, "too many": make([]any, MaxHealthProbes+1),
		"empty text": []any{"  "}, "not text": []any{3.0}, "repeated": []any{"A", "a"},
		"too long": []any{strings.Repeat("x", MaxProbeLength+1)},
	} {
		if _, err := parseProbes(raw); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	if got, err := parseProbes([]any{" one ", "two"}); err != nil || strings.Join(got, "|") != "one|two" {
		t.Fatalf("got %v err = %v", got, err)
	}
	if msg := ValidateSave(nil, map[string]any{KeyHealthProbes: []any{}}); msg == "" || strings.Contains(msg, "ghp") {
		t.Fatalf("save of no probes: %q", msg)
	}
	// A stored value that is not a list of texts reads as no probes: no Live source, never a default.
	if got := ParsePlatformSettings(map[string]any{KeyHealthProbes: "x"}).HealthProbes; len(got) != 0 {
		t.Fatalf("probes = %v", got)
	}
	if got := ParsePlatformSettings(nil).HealthProbes; len(got) != 4 {
		t.Fatalf("default probes = %v", got)
	}
	starters := []string{"What is the capital of France?", "Name a primary colour.", "what is the capital of france?"}
	cases := HealthCases(DefaultHealthProbes(), starters)
	if len(cases) != 6 || cases[0] != DefaultHealthProbes()[0] || cases[4] != starters[0] {
		t.Fatalf("cases = %v", cases)
	}
	many := make([]string, 20)
	for i := range many {
		many[i] = strings.Repeat("s", i+1)
	}
	if got := HealthCases(DefaultHealthProbes(), many); len(got) != MaxHealthCases || got[3] != DefaultHealthProbes()[3] {
		t.Fatalf("cap: %d", len(got))
	}
}

// A Hybrid agent that cannot use history falls to the Live run, which starts a
// run for it and clears the reason.
func TestHybridWithoutConsentFallsToARealLiveRun(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.consents.found = false
	live, _, evals, _ := newLive(t)
	f.runner.Live = live
	result, err := f.runner.Run(t.Context(), runRequest(ModeHybrid, TriggerScheduled))
	if err != nil || result.Fallback != "live" || result.FallbackReason != ReasonConsentMissing || f.store.reads != 0 || len(evals.started) != 1 {
		t.Fatalf("result = %+v err = %v reads = %d starts = %d", result, err, f.store.reads, len(evals.started))
	}
}
