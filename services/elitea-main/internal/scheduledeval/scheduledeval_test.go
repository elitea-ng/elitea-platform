package scheduledeval

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// fakeStore holds one agent. The PostgreSQL store has its own tests
// (internal/infra/db/repos).
type fakeStore struct {
	candidate Candidate
	version   Version
	suites    []releasegate.SuiteConfig
	reason    faults.Code
	started   time.Time
	ended     bool
	refusal   faults.Code
	runIDs    []int64
	unended   int
}

func (s *fakeStore) Candidates(_ context.Context, before time.Time, _ int) ([]Candidate, error) {
	if s.candidate.Attempt > 0 && (!s.ended || s.started.After(before)) {
		return nil, nil
	}
	return []Candidate{s.candidate}, nil
}
func (s *fakeStore) DefaultVersions(context.Context, int64, []int64) (map[int64]Version, error) {
	return map[int64]Version{s.candidate.ApplicationID: s.version}, nil
}
func (s *fakeStore) Observe(_ context.Context, _ Agent, seen *Mark, _ time.Time) error {
	s.candidate.Seen = seen
	return nil
}
func (s *fakeStore) Claim(_ context.Context, _ Candidate, reason faults.Code, now time.Time) (int64, error) {
	s.candidate.Attempt++
	s.reason, s.started, s.ended, s.refusal, s.runIDs = reason, now, false, "", nil
	return s.candidate.Attempt, nil
}
func (s *fakeStore) RecordRun(_ context.Context, _ Agent, _, runID int64, scored Mark) error {
	s.runIDs = append(s.runIDs, runID)
	s.candidate.Scored = &scored
	return nil
}
func (s *fakeStore) End(_ context.Context, _ Agent, _ int64, refusal faults.Code, _ time.Time) error {
	s.ended, s.refusal = true, refusal
	return nil
}
func (s *fakeStore) OpenAttempts(context.Context) ([]OpenAttempt, error) {
	if s.candidate.Attempt == 0 || s.ended {
		return nil, nil
	}
	return []OpenAttempt{{Agent: s.candidate.Agent, Attempt: s.candidate.Attempt, StartedAt: s.started, RunIDs: s.runIDs}}, nil
}
func (s *fakeStore) UnfinishedRuns(context.Context, int64, []int64) (int, error) {
	return s.unended, nil
}
func (s *fakeStore) ListSuites(context.Context, int64, int64) ([]releasegate.SuiteConfig, error) {
	return s.suites, nil
}

type fakeStarter struct {
	inputs []evaluation.RunStartInput
	actors []int
	agents []evaluation.SnapshotAgent
	// refuse answers the error of a dataset's start.
	refuse map[string]error
}

func (s *fakeStarter) Start(_ context.Context, _ string, input evaluation.RunStartInput, actor *int, agent *evaluation.SnapshotAgent) (evaluation.Run, error) {
	if err := s.refuse[input.DatasetID]; err != nil {
		return evaluation.Run{}, err
	}
	s.inputs = append(s.inputs, input)
	s.actors = append(s.actors, *actor)
	s.agents = append(s.agents, *agent)
	return evaluation.Run{ID: strconv.Itoa(100 + len(s.inputs))}, nil
}

type harness struct {
	*Scheduler
	store   *fakeStore
	starter *fakeStarter
	clock   time.Time
	allowed bool
}

func suite(dataset int64, days int) releasegate.SuiteConfig {
	score := 70.0
	config := releasegate.SuiteConfig{ApplicationID: 3, DatasetID: dataset, Criteria: []releasegate.Criterion{
		{DimensionID: "5", Kind: releasegate.CriterionThreshold, MinScore: &score}}}
	if days > 0 {
		config.ReevaluateEveryDays = &days
	}
	return config
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	actor := int64(11)
	h := &harness{
		store: &fakeStore{
			candidate: Candidate{Agent: Agent{TenantProjectID: 1, ApplicationID: 3}, Days: 7, ActorID: &actor},
			version:   Version{ID: 30, Instructions: "draft", ModelName: "m"},
			suites:    []releasegate.SuiteConfig{suite(4, 7)},
		},
		starter: &fakeStarter{refuse: map[string]error{}},
		clock:   time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC),
		allowed: true,
	}
	scheduler, err := New(h.store, h.starter, func(_ context.Context, _, user int64) (bool, error) {
		return h.allowed && user == 11, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h.Scheduler = scheduler.WithClock(func() time.Time { return h.clock })
	return h
}

// pass runs one pass after the clock moved by step.
func (h *harness) pass(t *testing.T, step time.Duration) Result {
	t.Helper()
	h.clock = h.clock.Add(step)
	result, err := h.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// score takes the agent to its first score.
func (h *harness) score(t *testing.T) {
	t.Helper()
	h.pass(t, 0)
	if result := h.pass(t, QuietPeriod); result.Started != 1 {
		t.Fatalf("first score: %+v", result)
	}
}

func TestANewUnpublishedAgentIsScoredOnceItIsQuiet(t *testing.T) {
	h := newHarness(t)
	h.store.suites = append(h.store.suites, suite(6, 0), suite(8, 30))

	if result := h.pass(t, 0); result.Waiting != 1 || len(h.starter.inputs) != 0 {
		t.Fatalf("the first look started a run: %+v", result)
	}
	if result := h.pass(t, QuietPeriod); result.Started != 1 || h.store.reason != faults.EvaluationScheduleNew {
		t.Fatalf("pass = %+v, reason %q", result, h.store.reason)
	}
	// Only the suites with a period run, as the user who saved it.
	if len(h.starter.inputs) != 2 || h.starter.inputs[0].DatasetID != "4" || h.starter.inputs[1].DatasetID != "8" ||
		!slices.Equal(h.starter.actors, []int{11, 11}) || !slices.Equal(h.store.runIDs, []int64{101, 102}) {
		t.Fatalf("inputs %+v, actors %v, runs %v", h.starter.inputs, h.starter.actors, h.store.runIDs)
	}
	input := h.starter.inputs[0]
	if input.TriggerType != evaluation.RunTriggerOfflineBatch || *input.ApplicationVersionID != 30 || *input.ApplicationID != 3 ||
		h.starter.agents[0] != (evaluation.SnapshotAgent{Instructions: "draft", ModelName: "m"}) {
		t.Fatalf("input %+v, agent %+v", input, h.starter.agents[0])
	}
}

func TestAFreshScoreIsCarriedForwardUntilItIsStale(t *testing.T) {
	h := newHarness(t)
	h.score(t)
	if result := h.pass(t, 2*24*time.Hour); result.CarriedForward != 1 || result.Started != 0 {
		t.Fatalf("two days later: %+v", result)
	}
	if result := h.pass(t, 5*24*time.Hour); result.Started != 1 || h.store.reason != faults.EvaluationScheduleStale {
		t.Fatalf("after the period: %+v, reason %q", result, h.store.reason)
	}
}

func TestAnUnfinishedScoreHoldsTheAgentBack(t *testing.T) {
	h := newHarness(t)
	h.score(t)
	h.store.unended = 1
	if result := h.pass(t, 30*24*time.Hour); result.Started != 0 {
		t.Fatalf("a second run beside an unfinished one: %+v", result)
	}
}

func TestManyEditsStartOneRunADay(t *testing.T) {
	h := newHarness(t)
	h.score(t)
	// An edit every 5 minutes for a day, seen by a pass each time.
	for edit := range 24 * 12 {
		h.store.version.Instructions = "edit " + strconv.Itoa(edit)
		h.pass(t, 5*time.Minute)
	}
	if len(h.starter.inputs) != 1 {
		t.Fatalf("%d runs after a day of edits, want the first one only", len(h.starter.inputs))
	}
	h.pass(t, 5*time.Minute)
	if result := h.pass(t, QuietPeriod); result.Started != 1 || h.store.reason != faults.EvaluationScheduleChanged {
		t.Fatalf("after the last edit: %+v, reason %q", result, h.store.reason)
	}
	if got := h.starter.agents[1].Instructions; got != "edit 287" {
		t.Fatalf("scored %q", got)
	}
}

func TestDueReason(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	version := Version{ID: 30, Instructions: "draft", ModelName: "m"}
	scored := func(v Version, age time.Duration) *Mark {
		return &Mark{VersionID: v.ID, Digest: v.Digest(), At: now.Add(-age)}
	}
	for name, test := range map[string]struct {
		candidate Candidate
		want      faults.Code
	}{
		"never scored":               {Candidate{}, faults.EvaluationScheduleNew},
		"differs from the release":   {Candidate{Release: &Version{ID: 20, Instructions: "released", ModelName: "m"}}, faults.EvaluationScheduleChanged},
		"covered by the release":     {Candidate{Release: &Version{ID: 20, Instructions: "draft", ModelName: "m"}}, ""},
		"another default version":    {Candidate{Scored: scored(Version{ID: 29, Instructions: "draft", ModelName: "m"}, time.Hour)}, faults.EvaluationScheduleChanged},
		"another model":              {Candidate{Scored: scored(Version{ID: 30, Instructions: "draft", ModelName: "n"}, time.Hour)}, faults.EvaluationScheduleChanged},
		"fresh":                      {Candidate{Scored: scored(version, 6*24*time.Hour)}, ""},
		"as old as the period":       {Candidate{Scored: scored(version, 7*24*time.Hour)}, faults.EvaluationScheduleStale},
		"stale, but now a release's": {Candidate{Scored: scored(version, 9*24*time.Hour), Release: &version}, ""},
	} {
		test.candidate.Days = 7
		if got := dueReason(test.candidate, version, now); got != test.want {
			t.Errorf("%s: reason %q, want %q", name, got, test.want)
		}
	}
}

func TestARefusedStartWaitsADay(t *testing.T) {
	refusedStart := func(err error) func(*harness) {
		return func(h *harness) { h.starter.refuse["4"] = err }
	}
	for name, test := range map[string]struct {
		arrange func(*harness)
		want    faults.Code
	}{
		"budget": {refusedStart(&apierr.APIError{Status: http.StatusPaymentRequired}), faults.EvaluationScheduleBudgetExhausted},
		"dimension that cannot be scored": {refusedStart(&apierr.APIError{Status: http.StatusNotImplemented}),
			faults.EvaluationScheduleNotRunnable},
		"store failure": {refusedStart(errors.New("down")), faults.EvaluationScheduleStartFailed},
		"no permission": {func(h *harness) { h.allowed = false }, faults.EvaluationScheduleActorRefused},
		"no user":       {func(h *harness) { h.store.candidate.ActorID = nil }, faults.EvaluationScheduleActorRefused},
		"deleted dataset": {func(h *harness) { h.store.suites[0].DatasetMissing = true },
			faults.EvaluationScheduleNotRunnable},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			test.arrange(h)
			h.pass(t, 0)
			if result := h.pass(t, QuietPeriod); result.Refused != 1 || h.store.refusal != test.want {
				t.Fatalf("pass = %+v, refusal %q, want %q", result, h.store.refusal, test.want)
			}
			for range 12 {
				h.pass(t, time.Hour)
			}
			if h.store.candidate.Attempt != 1 || len(h.starter.inputs) != 0 {
				t.Fatalf("%d attempts in the same day", h.store.candidate.Attempt)
			}
			if h.pass(t, 12*time.Hour); h.store.candidate.Attempt != 2 {
				t.Fatalf("%d attempts after a day, want 2", h.store.candidate.Attempt)
			}
		})
	}
}

func TestASuiteThatCannotRunDoesNotStopTheOthers(t *testing.T) {
	h := newHarness(t)
	h.store.suites = append(h.store.suites, suite(8, 7))
	h.starter.refuse["4"] = apierr.BadRequest("this dataset has no cases")
	h.score(t)
	if len(h.starter.inputs) != 1 || h.starter.inputs[0].DatasetID != "8" {
		t.Fatalf("inputs = %+v", h.starter.inputs)
	}
}

func TestAnInterruptedStartFreesItsSlotAndWaitsADay(t *testing.T) {
	h := newHarness(t)
	// A process claimed the agent and stopped before it started a run.
	if _, err := h.store.Claim(context.Background(), h.store.candidate, faults.EvaluationScheduleNew, h.clock); err != nil {
		t.Fatal(err)
	}
	if h.pass(t, startTimeout-time.Second); h.store.ended {
		t.Fatal("a start in progress was ended")
	}
	if h.pass(t, time.Second); h.store.refusal != faults.EvaluationScheduleInterrupted {
		t.Fatalf("refusal = %q", h.store.refusal)
	}
	if h.pass(t, time.Hour); h.store.candidate.Attempt != 1 {
		t.Fatal("the interrupted agent was attempted again at once")
	}
}
