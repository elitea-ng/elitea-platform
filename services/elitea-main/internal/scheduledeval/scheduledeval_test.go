package scheduledeval

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	clock     time.Time
	candidate Candidate
	version   Version
	suites    []releasegate.SuiteConfig
	reason    faults.Code
	started   time.Time
	ended     bool
	refusal   faults.Code
	runIDs    []objectids.ObjectID
	// runs are the stored evaluation runs, by uuid.
	runs      map[string]Run
	recordErr error
}

func (s *fakeStore) Now(context.Context) (time.Time, error) { return s.clock, nil }
func (s *fakeStore) Candidates(_ context.Context, before time.Time, _ int) ([]Candidate, error) {
	if s.candidate.Attempt > 0 && (!s.ended || s.started.After(before)) {
		return nil, nil
	}
	candidate := s.candidate
	candidate.Periods = map[objectids.ObjectID]int{}
	for _, suite := range s.suites {
		if suite.ReevaluateEveryDays != nil {
			candidate.Periods[suite.DatasetID] = *suite.ReevaluateEveryDays
		}
	}
	return []Candidate{candidate}, nil
}
func (s *fakeStore) DefaultVersions(context.Context, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]Version, error) {
	return map[objectids.ApplicationID]Version{s.candidate.ApplicationID: s.version}, nil
}
func (s *fakeStore) Observe(_ context.Context, _ Agent, seen *Mark, since, _ time.Time) error {
	s.candidate.Seen, s.candidate.SeenSince = seen, since
	return nil
}
func (s *fakeStore) Claim(_ context.Context, _ Candidate, reason faults.Code, now time.Time) (int64, error) {
	s.candidate.Attempt++
	s.reason, s.started, s.ended, s.refusal, s.runIDs = reason, now, false, "", nil
	return s.candidate.Attempt, nil
}
func (s *fakeStore) RecordRun(_ context.Context, _ Agent, _ int64, run Run, now time.Time) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	s.runIDs = append(s.runIDs, run.ID)
	if !s.candidate.Scored.matches(run.Version) {
		s.candidate.SuiteScores = map[objectids.ObjectID]time.Time{}
	}
	s.candidate.Scored = &Mark{VersionID: run.Version.ID, Digest: run.Version.Digest()}
	s.candidate.SuiteScores[run.DatasetID] = now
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
func (s *fakeStore) AttemptRuns(_ context.Context, _ objectids.ProjectID, uuids []string) ([]Run, error) {
	var found []Run
	for _, id := range uuids {
		if run, ok := s.runs[id]; ok {
			found = append(found, run)
		}
	}
	return found, nil
}
func (s *fakeStore) ListSuites(context.Context, objectids.ProjectID, objectids.ApplicationID) ([]releasegate.SuiteConfig, error) {
	return s.suites, nil
}

type fakeStarter struct {
	store  *fakeStore
	inputs []evaluation.RunStartInput
	actors []objectids.UserID
	agents []evaluation.SnapshotAgent
	// refuse answers the error of a dataset's start.
	refuse map[string]error
	// loseAnswer stores the run and answers an error.
	loseAnswer bool
	// budgets are the answers of the budget reads, in order; then not used up.
	budgets []budgetAnswer
}

type budgetAnswer struct {
	exhausted bool
	err       error
}

func (s *fakeStarter) ProjectBudgetExhausted(context.Context, string) (bool, error) {
	if len(s.budgets) == 0 {
		return false, nil
	}
	answer := s.budgets[0]
	s.budgets = s.budgets[1:]
	return answer.exhausted, answer.err
}

func (s *fakeStarter) Start(_ context.Context, _ string, input evaluation.RunStartInput, actor *objectids.UserID, agent *evaluation.SnapshotAgent) (evaluation.Run, error) {
	if err := s.refuse[input.DatasetID]; err != nil {
		return evaluation.Run{}, err
	}
	s.inputs = append(s.inputs, input)
	s.actors = append(s.actors, *actor)
	s.agents = append(s.agents, *agent)
	id := int64(100 + len(s.inputs))
	dataset, err := objectids.ParseObjectID(input.DatasetID)
	if err != nil {
		return evaluation.Run{}, err
	}
	s.store.runs[input.UUID] = Run{ID: objectids.ObjectIDFromTestNumber(uint64(id)), DatasetID: dataset, Version: Version{
		ID: *input.ApplicationVersionID, Instructions: agent.Instructions, ModelName: agent.ModelName}}
	if s.loseAnswer {
		return evaluation.Run{}, errors.New("the answer was lost")
	}
	return evaluation.Run{ID: strconv.FormatInt(id, 10)}, nil
}

// datasets answers the datasets of the runs that started, in order.
func (s *fakeStarter) datasets() []string {
	var ids []string
	for _, input := range s.inputs {
		ids = append(ids, input.DatasetID)
	}
	return ids
}

type harness struct {
	*Scheduler
	store   *fakeStore
	starter *fakeStarter
	allowed bool
}

func suite(dataset int64, days int) releasegate.SuiteConfig {
	score := 70.0
	actor := objectids.UserIDFromTestNumber(11)
	config := releasegate.SuiteConfig{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(uint64(dataset)), UpdatedBy: &actor, Criteria: []releasegate.Criterion{
		{DimensionID: oid(5), Kind: releasegate.CriterionThreshold, MinScore: &score}}}
	if days > 0 {
		config.ReevaluateEveryDays = &days
	}
	return config
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	store := &fakeStore{
		clock:     time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC),
		candidate: Candidate{Agent: Agent{TenantProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3)}},
		version:   Version{ID: objectids.ApplicationVersionIDFromTestNumber(30), Instructions: "draft", ModelName: "m"},
		suites:    []releasegate.SuiteConfig{suite(4, 7)},
		runs:      map[string]Run{},
	}
	h := &harness{store: store, starter: &fakeStarter{store: store, refuse: map[string]error{}}, allowed: true}
	scheduler, err := New(h.store, h.starter, h.starter, func(_ context.Context, _ objectids.ProjectID, user objectids.UserID) (bool, error) {
		return h.allowed && user == objectids.UserIDFromTestNumber(11), nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h.Scheduler = scheduler
	return h
}

// pass runs one pass after the clock moved by step.
func (h *harness) pass(t *testing.T, step time.Duration) Result {
	t.Helper()
	h.store.clock = h.store.clock.Add(step)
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
	if len(h.starter.inputs) != 2 || h.starter.inputs[0].DatasetID != oid(4) || h.starter.inputs[1].DatasetID != oid(8) ||
		!slices.Equal(h.starter.actors, []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(11)}) || !slices.Equal(h.store.runIDs, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(101), objectids.ObjectIDFromTestNumber(102)}) {
		t.Fatalf("inputs %+v, actors %v, runs %v", h.starter.inputs, h.starter.actors, h.store.runIDs)
	}
	input := h.starter.inputs[0]
	if input.TriggerType != evaluation.RunTriggerOfflineBatch || *input.ApplicationVersionID != objectids.ApplicationVersionIDFromTestNumber(30) || *input.ApplicationID != objectids.ApplicationIDFromTestNumber(3) ||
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
	for id, run := range h.store.runs {
		run.Unfinished = true
		h.store.runs[id] = run
	}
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

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	version := Version{ID: objectids.ApplicationVersionIDFromTestNumber(30), Instructions: "draft", ModelName: "m"}
	scored := func(v Version, four, eight time.Duration) Candidate {
		return Candidate{Scored: &Mark{VersionID: v.ID, Digest: v.Digest()},
			SuiteScores: map[objectids.ObjectID]time.Time{objectids.ObjectIDFromTestNumber(4): now.Add(-four), objectids.ObjectIDFromTestNumber(8): now.Add(-eight)}}
	}
	covered := scored(version, 90*day, 90*day)
	covered.Release = &version
	oneSuite := scored(version, day/2, 0)
	delete(oneSuite.SuiteScores, objectids.ObjectIDFromTestNumber(8))
	for name, test := range map[string]struct {
		candidate Candidate
		want      faults.Code
		datasets  []objectids.ObjectID
	}{
		"never scored": {Candidate{}, faults.EvaluationScheduleNew, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4), objectids.ObjectIDFromTestNumber(8)}},
		"differs from the release": {Candidate{Release: &Version{ID: objectids.ApplicationVersionIDFromTestNumber(20), Instructions: "released", ModelName: "m"}},
			faults.EvaluationScheduleChanged, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4), objectids.ObjectIDFromTestNumber(8)}},
		"covered by the release": {Candidate{Release: &Version{ID: objectids.ApplicationVersionIDFromTestNumber(20), Instructions: "draft", ModelName: "m"}}, "", nil},
		"another default version": {scored(Version{ID: objectids.ApplicationVersionIDFromTestNumber(29), Instructions: "draft", ModelName: "m"}, 0, 0),
			faults.EvaluationScheduleChanged, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4), objectids.ObjectIDFromTestNumber(8)}},
		"another model": {scored(Version{ID: objectids.ApplicationVersionIDFromTestNumber(30), Instructions: "draft", ModelName: "n"}, 0, 0),
			faults.EvaluationScheduleChanged, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4), objectids.ObjectIDFromTestNumber(8)}},
		"fresh":                    {scored(version, day/2, 29*day), "", nil},
		"one suite is stale":       {scored(version, day, 29*day), faults.EvaluationScheduleStale, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4)}},
		"both are stale":           {scored(version, day, 30*day), faults.EvaluationScheduleStale, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(4), objectids.ObjectIDFromTestNumber(8)}},
		"one suite has no score":   {oneSuite, faults.EvaluationScheduleNew, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(8)}},
		"stale, but now a release": {covered, "", nil},
	} {
		test.candidate.Periods = map[objectids.ObjectID]int{objectids.ObjectIDFromTestNumber(4): 1, objectids.ObjectIDFromTestNumber(8): 30}
		reason, datasets := due(test.candidate, version, now)
		if got := slices.SortedFunc(maps.Keys(datasets), objectids.ObjectID.Compare); reason != test.want || !slices.Equal(got, test.datasets) {
			t.Errorf("%s: %q %v, want %q %v", name, reason, got, test.want, test.datasets)
		}
	}
}

// A suite runs on its own period, not on the shortest one of the agent.
func TestEachSuiteKeepsItsOwnPeriod(t *testing.T) {
	h := newHarness(t)
	h.store.suites = []releasegate.SuiteConfig{suite(4, 1), suite(8, 30)}
	h.score(t)
	for range 29 {
		h.pass(t, 24*time.Hour)
	}
	if runs := h.starter.datasets(); len(runs) != 31 || strings.Count(strings.Join(runs, " "), oid(8)) != 1 {
		t.Fatalf("runs after 29 days: %v", runs)
	}
	h.pass(t, 24*time.Hour)
	if runs := h.starter.datasets(); strings.Count(strings.Join(runs, " "), oid(8)) != 2 {
		t.Fatalf("runs after 30 days: %v", runs)
	}
}

// The budget is read before each run. A suite that the budget refused is tried
// again after a day, alone.
func TestTheBudgetIsReadBeforeEachRun(t *testing.T) {
	h := newHarness(t)
	h.store.suites = append(h.store.suites, suite(8, 7), suite(9, 7))
	h.starter.budgets = []budgetAnswer{{}, {exhausted: true}}
	h.score(t)
	if runs := h.starter.datasets(); !slices.Equal(runs, []string{oid(4)}) {
		t.Fatalf("runs = %v, want the one before the budget was used up", runs)
	}
	h.pass(t, 23*time.Hour)
	if len(h.starter.inputs) != 1 {
		t.Fatal("the refused suites were tried again on the same day")
	}
	h.pass(t, time.Hour)
	if runs := h.starter.datasets(); !slices.Equal(runs, []string{oid(4), oid(8), oid(9)}) {
		t.Fatalf("runs after a day = %v", runs)
	}
}

// The permission is checked at each attempt, for the user who saved last.
func TestTheUserIsCheckedAtEachAttempt(t *testing.T) {
	h := newHarness(t)
	h.score(t)
	h.allowed = false
	if result := h.pass(t, 7*24*time.Hour); result.Refused != 1 || h.store.refusal != faults.EvaluationScheduleActorRefused {
		t.Fatalf("pass = %+v, refusal %q", result, h.store.refusal)
	}
	h.allowed = true
	other := objectids.UserIDFromTestNumber(12)
	h.store.suites[0].UpdatedBy = &other
	if result := h.pass(t, 24*time.Hour); result.Refused != 1 || len(h.starter.inputs) != 1 {
		t.Fatalf("a run was made for the earlier user: %+v", result)
	}
}

// A run that exists but was not recorded (the process stopped, or an answer
// was lost) holds its slot, counts as the score and is not started again.
func TestAnUnrecordedRunIsFound(t *testing.T) {
	for name, arrange := range map[string]func(*harness){
		"not recorded":    func(h *harness) { h.store.recordErr = errors.New("stopped") },
		"the answer lost": func(h *harness) { h.starter.loseAnswer = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			arrange(h)
			h.pass(t, 0)
			h.store.clock = h.store.clock.Add(QuietPeriod)
			_, _ = h.Pass(context.Background())
			if len(h.starter.inputs) != 1 {
				t.Fatalf("%d runs", len(h.starter.inputs))
			}
			var id string
			for id = range h.store.runs {
				run := h.store.runs[id]
				run.Unfinished = true
				h.store.runs[id] = run
			}
			h.store.recordErr, h.starter.loseAnswer = nil, false

			if h.pass(t, 2*startTimeout); h.store.ended || !slices.Contains(h.store.runIDs, objectids.ObjectIDFromTestNumber(101)) {
				t.Fatalf("the slot was freed under a live run (refusal %q, runs %v)", h.store.refusal, h.store.runIDs)
			}
			run := h.store.runs[id]
			run.Unfinished = false
			h.store.runs[id] = run
			h.pass(t, time.Minute)
			if result := h.pass(t, 24*time.Hour); !h.store.ended || h.store.refusal != "" || result.CarriedForward != 1 ||
				len(h.starter.inputs) != 1 {
				t.Fatalf("after the run ended: %+v, refusal %q, %d runs", result, h.store.refusal, len(h.starter.inputs))
			}
		})
	}
}

func TestARefusedStartWaitsADay(t *testing.T) {
	refusedStart := func(err error) func(*harness) {
		return func(h *harness) { h.starter.refuse[oid(4)] = err }
	}
	for name, test := range map[string]struct {
		arrange func(*harness)
		want    faults.Code
	}{
		"budget": {refusedStart(&apierr.APIError{Status: http.StatusPaymentRequired}), faults.EvaluationScheduleBudgetExhausted},
		"dimension that cannot be scored": {refusedStart(&apierr.APIError{Status: http.StatusNotImplemented}),
			faults.EvaluationScheduleNotRunnable},
		"agent not in the project": {refusedStart(faults.New(faults.EvaluationAgentNotInProject, nil)),
			faults.EvaluationScheduleNotRunnable},
		"version of another agent": {refusedStart(faults.New(faults.EvaluationVersionNotOfAgent, nil)),
			faults.EvaluationScheduleNotRunnable},
		"store failure": {refusedStart(errors.New("down")), faults.EvaluationScheduleStartFailed},
		"no permission": {func(h *harness) { h.allowed = false }, faults.EvaluationScheduleActorRefused},
		"no user":       {func(h *harness) { h.store.suites[0].UpdatedBy = nil }, faults.EvaluationScheduleActorRefused},
		"budget that cannot be read": {func(h *harness) {
			h.starter.budgets = []budgetAnswer{{err: errors.New("down")}, {err: errors.New("down")}}
		}, faults.EvaluationScheduleStartFailed},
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
	h.starter.refuse[oid(4)] = apierr.BadRequest("this dataset has no cases")
	h.score(t)
	if len(h.starter.inputs) != 1 || h.starter.inputs[0].DatasetID != oid(8) {
		t.Fatalf("inputs = %+v", h.starter.inputs)
	}
}

func TestAnInterruptedStartFreesItsSlotAndWaitsADay(t *testing.T) {
	h := newHarness(t)
	// A process claimed the agent and stopped before it started a run.
	if _, err := h.store.Claim(context.Background(), h.store.candidate, faults.EvaluationScheduleNew, h.store.clock); err != nil {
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

// oid is the text of the test object id n.
func oid(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }
