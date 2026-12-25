package releasegate

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// fakeStore keeps gates in memory with the store's rules: a settled gate's
// outcome is written once and an override once.
type fakeStore struct {
	suites   []SuiteConfig
	versions map[objectids.ApplicationVersionID]objectids.ApplicationID
	releases map[objectids.ReleaseID]Release
	head     *Release
	gates    map[objectids.ObjectID]*GateResult
	nextID   int64
	addErr   error
	due      []ScheduledDue
}

func newFakeStore() *fakeStore {
	return &fakeStore{versions: map[objectids.ApplicationVersionID]objectids.ApplicationID{}, releases: map[objectids.ReleaseID]Release{}, gates: map[objectids.ObjectID]*GateResult{}}
}

func (s *fakeStore) ListSuites(context.Context, objectids.ProjectID, objectids.ApplicationID) ([]SuiteConfig, error) {
	return append([]SuiteConfig(nil), s.suites...), nil
}
func (s *fakeStore) PutSuite(_ context.Context, _ objectids.ProjectID, suite SuiteConfig) (SuiteConfig, error) {
	s.suites = append(s.suites, suite)
	return suite, nil
}
func (s *fakeStore) DeleteSuite(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ObjectID) (bool, error) {
	return false, nil
}
func (s *fakeStore) DatasetApplication(context.Context, objectids.ProjectID, objectids.ObjectID) (*objectids.ApplicationID, error) {
	return nil, nil
}
func (s *fakeStore) VersionApplication(_ context.Context, _ objectids.ProjectID, versionID objectids.ApplicationVersionID) (objectids.ApplicationID, error) {
	application, found := s.versions[versionID]
	if !found {
		return objectids.ApplicationID{}, ErrVersionNotFound
	}
	return application, nil
}
func (s *fakeStore) Release(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, releaseID objectids.ReleaseID) (Release, error) {
	release, found := s.releases[releaseID]
	if !found {
		return Release{}, ErrReleaseNotFound
	}
	return release, nil
}
func (s *fakeStore) CurrentRelease(context.Context, objectids.ProjectID, objectids.ApplicationID) (*Release, error) {
	return s.head, nil
}
func (s *fakeStore) CreateGate(_ context.Context, gate GateResult) (objectids.ObjectID, error) {
	s.nextID++
	gate.ID = objectids.V4FromTestNumber[objectids.ObjectID](uint64(s.nextID))
	gate.CreatedAt = time.Now()
	if gate.State != StatePending {
		now := time.Now()
		gate.EvaluatedAt = &now
	}
	s.gates[gate.ID] = &gate
	return gate.ID, nil
}
func (s *fakeStore) AddGateRuns(_ context.Context, _ objectids.ProjectID, gateID objectids.ObjectID, runs []GateRun) error {
	if s.addErr != nil {
		return s.addErr
	}
	gate := s.gates[gateID]
	gate.Runs = append(gate.Runs, runs...)
	return nil
}
func (s *fakeStore) FinishStart(_ context.Context, _ objectids.ProjectID, gateID objectids.ObjectID) error {
	s.gates[gateID].Starting = false
	return nil
}
func (s *fakeStore) GetGate(_ context.Context, _ objectids.ProjectID, gateID objectids.ObjectID) (GateResult, error) {
	gate, found := s.gates[gateID]
	if !found {
		return GateResult{}, ErrGateNotFound
	}
	return *gate, nil
}
func (s *fakeStore) ListGates(context.Context, objectids.ProjectID, objectids.ApplicationID, int) ([]GateResult, error) {
	return nil, nil
}
func (s *fakeStore) SettleGate(_ context.Context, _ objectids.ProjectID, gateID objectids.ObjectID, state string, outcome []SuiteOutcome, failures []GateFailure) error {
	gate := s.gates[gateID]
	if gate.State != StatePending {
		return nil
	}
	now := time.Now()
	gate.State, gate.Outcome, gate.Failures, gate.EvaluatedAt, gate.Starting = state, outcome, failures, &now, false
	return nil
}
func (s *fakeStore) OverrideGate(_ context.Context, _ objectids.ProjectID, gateID objectids.ObjectID, actorID objectids.UserID, reason string) error {
	gate := s.gates[gateID]
	if gate.State != StateFailed {
		return ErrGateNotFailed
	}
	if gate.Override != nil {
		return ErrAlreadyOverridden
	}
	gate.Override = &Override{ActorID: actorID, Reason: reason, At: time.Now()}
	return nil
}
func (s *fakeStore) PendingGates(context.Context, int) ([]GateKey, error) {
	var keys []GateKey
	for id, gate := range s.gates {
		if gate.State == StatePending {
			keys = append(keys, GateKey{TenantProjectID: objectids.ProjectIDFromTestNumber(1), GateID: id})
		}
	}
	return keys, nil
}
func (s *fakeStore) DueScheduled(context.Context, time.Time, int) ([]ScheduledDue, error) {
	return s.due, nil
}
func (s *fakeStore) ReferenceRuns(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ReleaseID) ([]GateRun, error) {
	return nil, nil
}
func (s *fakeStore) ScheduledGatesSince(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ReleaseID, time.Time, int) ([]objectids.ObjectID, error) {
	var ids []objectids.ObjectID
	for n := s.nextID; n > 0; n-- {
		id := objectids.V4FromTestNumber[objectids.ObjectID](uint64(n))
		if gate, found := s.gates[id]; found && gate.Kind == KindScheduled {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// fakeRuns stores runs started by fakeStarter and answers them back.
type fakeRuns struct {
	runs    map[string]*evaluation.Run
	results map[string][]evaluation.RunResult
	cases   map[string][]evaluation.DatasetCase
}

func newFakeRuns() *fakeRuns {
	return &fakeRuns{
		runs: map[string]*evaluation.Run{}, results: map[string][]evaluation.RunResult{},
		cases: map[string][]evaluation.DatasetCase{},
	}
}

func (r *fakeRuns) GetRun(_ context.Context, _, runID string) (evaluation.Run, error) {
	run, found := r.runs[runID]
	if !found {
		return evaluation.Run{}, apierr.NotFound("run not found")
	}
	return *run, nil
}
func (r *fakeRuns) ListResults(_ context.Context, _, runID string, _ evaluation.ResultPage) ([]evaluation.RunResult, int, error) {
	return r.results[runID], len(r.results[runID]), nil
}
func (r *fakeRuns) DatasetCases(_ context.Context, _, datasetID string) ([]evaluation.DatasetCase, error) {
	return r.cases[datasetID], nil
}
func (r *fakeRuns) AgentVersion(_ context.Context, _ string, versionID objectids.ApplicationVersionID) (evaluation.AgentVersion, error) {
	return evaluation.AgentVersion{ID: versionID, Instructions: "draft instructions", ModelName: "m"}, nil
}

func (r *fakeRuns) finish(runID string, status string, results ...evaluation.RunResult) {
	r.runs[runID].Status = status
	r.results[runID] = results
}

type fakeStarter struct {
	runs    *fakeRuns
	started []evaluation.RunStartInput
	agents  []*evaluation.SnapshotAgent
	refuse  error
	// failAfter, when positive, fails every start after that many with a
	// store error (not a client refusal).
	failAfter int
	cancelled []string
}

func (s *fakeStarter) CancelRun(_ context.Context, _, runID string) error {
	s.cancelled = append(s.cancelled, runID)
	return nil
}

func (s *fakeStarter) Start(_ context.Context, _ string, input evaluation.RunStartInput, _ *objectids.UserID, agent *evaluation.SnapshotAgent) (evaluation.Run, error) {
	if s.refuse != nil {
		return evaluation.Run{}, s.refuse
	}
	if s.failAfter > 0 && len(s.started) >= s.failAfter {
		return evaluation.Run{}, errors.New("the evaluation store is down")
	}
	s.started = append(s.started, input)
	s.agents = append(s.agents, agent)
	id := oid(uint64(len(s.runs.runs)) + 100)
	run := evaluation.Run{ID: id, DatasetID: input.DatasetID, ApplicationVersionID: input.ApplicationVersionID, Status: evaluation.RunStatusCreated}
	s.runs.runs[id] = &run
	return run, nil
}

func newTestGate(t *testing.T) (*Gate, *fakeStore, *fakeRuns, *fakeStarter) {
	t.Helper()
	store, runs := newFakeStore(), newFakeRuns()
	starter := &fakeStarter{runs: runs}
	gate, err := New(store, runs, starter, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store.versions[objectids.ApplicationVersionIDFromTestNumber(30)] = objectids.ApplicationIDFromTestNumber(3)
	store.releases[objectids.V4FromTestNumber[objectids.ReleaseID](5)] = Release{ID: objectids.V4FromTestNumber[objectids.ReleaseID](5), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(20), Instructions: "released instructions", ModelName: "m"}
	runs.cases[oid(4)] = []evaluation.DatasetCase{{ID: oid(7), Input: "What is Go?"}, {ID: oid(8), Input: "And Rust?"}}
	return gate, store, runs, starter
}

func TestStartGateWithNoSuitePasses(t *testing.T) {
	gate, store, _, starter := newTestGate(t)
	release := objectids.V4FromTestNumber[objectids.ReleaseID](5)

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), &release)
	if err != nil {
		t.Fatal(err)
	}
	result, err := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StatePassed || len(result.Suites) != 0 || result.EvaluatedAt == nil {
		t.Fatalf("result = %+v", result)
	}
	if len(starter.started) != 0 || len(store.gates) != 1 {
		t.Fatalf("started %d runs, stored %d gates", len(starter.started), len(store.gates))
	}
}

func TestStartGateRunsRegressionAgainstBothAndSettlesOnRead(t *testing.T) {
	gate, store, runs, starter := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true, Criteria: []Criterion{threshold(oid(1), 50)}}}
	release := objectids.V4FromTestNumber[objectids.ReleaseID](5)

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), &release)
	if err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 2 {
		t.Fatalf("started %d runs, want the candidate and the baseline", len(starter.started))
	}
	if *starter.started[0].ApplicationVersionID != objectids.ApplicationVersionIDFromTestNumber(30) || *starter.started[1].ApplicationVersionID != objectids.ApplicationVersionIDFromTestNumber(20) {
		t.Fatalf("versions = %s, %s", *starter.started[0].ApplicationVersionID, *starter.started[1].ApplicationVersionID)
	}
	if starter.agents[1].Instructions != "released instructions" || starter.agents[0].Instructions != "draft instructions" {
		t.Fatalf("frozen agents = %+v, %+v", starter.agents[0], starter.agents[1])
	}

	result, err := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil || result.State != StatePending {
		t.Fatalf("before the runs finish: %s %v", result.State, err)
	}

	candidate, baseline := result.Runs[0], result.Runs[1]
	runs.finish(baseline.EvalRunID.String(), evaluation.RunStatusFinished,
		ok(oid(7), oid(1), 100, met(true)), ok(oid(8), oid(1), 100, met(true)))
	runs.finish(candidate.EvalRunID.String(), evaluation.RunStatusFinished,
		ok(oid(7), oid(1), 100, met(true)), ok(oid(8), oid(1), 0, met(false)))

	result, err = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFailed {
		t.Fatalf("state = %s", result.State)
	}
	var regression *GateFailure
	for index := range result.Failures {
		if result.Failures[index].Code == FailureRegression {
			regression = &result.Failures[index]
		}
	}
	if regression == nil || len(regression.Cases) != 1 || regression.Cases[0].CaseID != oid(8) || regression.Cases[0].Name != "And Rust?" {
		t.Fatalf("failures = %+v", result.Failures)
	}
	if !result.Blocks() {
		t.Fatal("a failed gate must block")
	}

	// The override: a reason is required, it is recorded once, and the
	// gate stays failed but no longer blocks.
	if err := gate.Override(context.Background(), objectids.ProjectIDFromTestNumber(1), id, objectids.UserIDFromTestNumber(9), "  "); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("empty reason: %v", err)
	}
	if err := gate.Override(context.Background(), objectids.ProjectIDFromTestNumber(1), id, objectids.UserIDFromTestNumber(9), "accepted: case 8 is obsolete"); err != nil {
		t.Fatal(err)
	}
	if err := gate.Override(context.Background(), objectids.ProjectIDFromTestNumber(1), id, objectids.UserIDFromTestNumber(9), "again"); !errors.Is(err, ErrAlreadyOverridden) {
		t.Fatalf("second override: %v", err)
	}
	result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StateFailed || result.Override == nil || result.Override.ActorID != objectids.UserIDFromTestNumber(9) || result.Blocks() {
		t.Fatalf("after override: %+v", result)
	}
}

func TestStartGateErroredRunFailsTheGate(t *testing.T) {
	gate, store, runs, _ := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if len(result.Runs) != 1 {
		t.Fatalf("runs = %+v, want the candidate only (no release)", result.Runs)
	}
	runs.runs[result.Runs[0].EvalRunID.String()].Status = evaluation.RunStatusErrored

	result, err = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFailed || result.Failures[0].Code != FailureRunErrored {
		t.Fatalf("result = %s %+v", result.State, result.Failures)
	}
	if err := gate.Override(context.Background(), objectids.ProjectIDFromTestNumber(1), id, objectids.UserID{}, "reason"); !errors.Is(err, ErrInvalidActor) {
		t.Fatalf("override with no actor: %v", err)
	}
}

func TestStartGateWithAnUnrunnableSuiteFailsAtOnce(t *testing.T) {
	gate, store, _, starter := newTestGate(t)
	store.suites = []SuiteConfig{
		{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(6), Criteria: []Criterion{threshold(oid(1), 50)}, DatasetMissing: true},
	}

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 0 {
		t.Fatalf("started %d runs; the preflight must refuse before any run", len(starter.started))
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StateFailed || len(result.Failures) != 1 ||
		result.Failures[0].Code != FailureSuiteNotRunnable || result.Failures[0].DatasetID != objectids.ObjectIDFromTestNumber(6) {
		t.Fatalf("result = %s %+v", result.State, result.Failures)
	}

	// A refusal of the run start (a dimension the ai engine cannot score)
	// fails the gate the same way.
	store.suites = store.suites[:1]
	starter.refuse = apierr.NotImplemented("dimension x cannot be scored")
	id, err = gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StateFailed || result.Failures[0].Code != FailureSuiteNotRunnable {
		t.Fatalf("refused start: %s %+v", result.State, result.Failures)
	}
}

// #3455: the run start refuses a version that is not the agent's with a named
// fault; the gate fails the suite with that sentence and not with a store error.
func TestStartGateFailsWhenTheRunStartNamesAForeignVersion(t *testing.T) {
	gate, store, _, starter := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
	starter.refuse = faults.New(faults.EvaluationVersionNotOfAgent, nil)

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatalf("a refused start is a failed gate, not an error: %v", err)
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StateFailed || len(result.Failures) != 1 || result.Failures[0].Code != FailureSuiteNotRunnable ||
		!strings.Contains(result.Failures[0].Message, faults.EvaluationVersionNotOfAgent.Sentence()) {
		t.Fatalf("result = %s %+v", result.State, result.Failures)
	}
}

func TestStartGateRefusesAVersionOfAnotherAgent(t *testing.T) {
	gate, store, _, _ := newTestGate(t)
	store.versions[objectids.ApplicationVersionIDFromTestNumber(31)] = objectids.ApplicationIDFromTestNumber(99)
	if _, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(31), nil); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("err = %v", err)
	}
	release := objectids.V4FromTestNumber[objectids.ReleaseID](77)
	if _, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), &release); !errors.Is(err, ErrReleaseNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestRegressedSinceAnswersAFailedScheduledGate(t *testing.T) {
	gate, store, runs, _ := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
	head := store.releases[objectids.V4FromTestNumber[objectids.ReleaseID](5)]
	store.head = &head

	none, err := gate.RegressedSince(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), time.Time{})
	if err != nil || none != nil {
		t.Fatalf("no scheduled gate: %v %v", none, err)
	}

	id, err := gate.StartScheduled(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), nil)
	if err != nil || !id.Valid() {
		t.Fatalf("StartScheduled = %d, %v", id, err)
	}
	stored := store.gates[id]
	if stored.Kind != KindScheduled || stored.CandidateVersionID != objectids.ApplicationVersionIDFromTestNumber(20) {
		t.Fatalf("scheduled gate = %+v", stored)
	}
	runs.finish(stored.Runs[0].EvalRunID.String(), evaluation.RunStatusFinished, ok(oid(7), oid(1), 10, nil))

	// The routine's pass settles the gate without a reader.
	pass, err := gate.Pass(context.Background())
	if err != nil || pass.Settled != 1 {
		t.Fatalf("pass = %+v, %v", pass, err)
	}
	regressed, err := gate.RegressedSince(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), time.Time{})
	if err != nil || regressed == nil || regressed.ID != id || regressed.Failures[0].Code != FailureThresholdNotMet {
		t.Fatalf("RegressedSince = %+v, %v", regressed, err)
	}
}

func TestScheduledGateWithARefusedUserRunsNothing(t *testing.T) {
	gate, store, _, starter := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
	head := store.releases[objectids.V4FromTestNumber[objectids.ReleaseID](5)]
	store.head = &head
	gate.WithActorCheck(func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return false, nil })
	actor := objectids.UserIDFromTestNumber(11)

	id, err := gate.StartScheduled(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), &actor)
	if err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 0 {
		t.Fatalf("started %d runs for a refused user", len(starter.started))
	}
	stored := store.gates[id]
	if stored.State != StateFailed || stored.Failures[0].Code != FailureScheduleActorRefused {
		t.Fatalf("gate = %+v", stored)
	}
	// No evaluation ran, so it is not a regression.
	if regressed, _ := gate.RegressedSince(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), time.Time{}); regressed != nil {
		t.Fatalf("RegressedSince = %+v", regressed)
	}
}

// TestStartGateFailedStartRecordsAFailedGate proves a run that cannot start
// half way leaves a failed gate (gate_start_failed) holding the runs that
// did start, cancelled, instead of an error and orphan runs.
func TestStartGateFailedStartRecordsAFailedGate(t *testing.T) {
	gate, store, runs, starter := newTestGate(t)
	runs.cases[oid(9)] = []evaluation.DatasetCase{{ID: oid(1), Input: "Hi"}}
	store.suites = []SuiteConfig{
		{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(9), Criteria: []Criterion{threshold(oid(1), 50)}},
	}
	starter.failAfter = 1

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil || !id.Valid() {
		t.Fatalf("StartGate = %d, %v; want a gate and no error", id, err)
	}
	result, err := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFailed || len(result.Failures) != 1 || result.Failures[0].Code != FailureStartFailed {
		t.Fatalf("result = %s %+v", result.State, result.Failures)
	}
	if len(result.Runs) != 1 || len(starter.cancelled) != 1 ||
		starter.cancelled[0] != result.Runs[0].EvalRunID.String() {
		t.Fatalf("runs = %+v, cancelled = %v", result.Runs, starter.cancelled)
	}
}

// TestStartingGateIsNotEvaluatedUntilStarted proves a gate whose runs are
// still being started stays pending, and one whose start never finished
// settles failed after startTimeout.
func TestStartingGateIsNotEvaluatedUntilStarted(t *testing.T) {
	gate, store, _, _ := newTestGate(t)
	suites := []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
	id, err := store.CreateGate(context.Background(), GateResult{
		TenantProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Kind: KindChange, CandidateVersionID: objectids.ApplicationVersionIDFromTestNumber(30),
		State: StatePending, Suites: suites, Starting: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil || result.State != StatePending {
		t.Fatalf("a starting gate = %s, %v; want pending", result.State, err)
	}
	gate.now = func() time.Time { return time.Now().Add(startTimeout + time.Minute) }
	result, err = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil || result.State != StateFailed || result.Failures[0].Code != FailureStartFailed {
		t.Fatalf("a stale starting gate = %s %+v, %v", result.State, result.Failures, err)
	}
}

// A result that waits for a human score is undecided: the gate stays pending
// while any is left, and settles once the reviewer has scored it (issue 2008).
func TestStartGateStaysPendingWhileAResultAwaitsAHumanScore(t *testing.T) {
	gate, store, runs, _ := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}

	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	runID := result.Runs[0].EvalRunID.String()

	pending := evaluation.RunResult{DatasetCaseID: oid(8), DimensionID: oid(1), Status: evaluation.ResultStatusPendingHuman}
	runs.finish(runID, evaluation.RunStatusFinished, ok(oid(7), oid(1), 100, met(true)), pending)

	result, err = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StatePending {
		t.Fatalf("a result awaiting a human score must leave the gate pending, got %s %+v", result.State, result.Failures)
	}

	runs.finish(runID, evaluation.RunStatusFinished, ok(oid(7), oid(1), 100, met(true)), ok(oid(8), oid(1), 90, met(true)))
	result, err = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StatePassed {
		t.Fatalf("after the human score the gate must decide, got %s %+v", result.State, result.Failures)
	}
}

func TestPendingGateSaysItWaitsForHumanScores(t *testing.T) {
	gate, store, runs, _ := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	runID := result.Runs[0].EvalRunID.String()
	pending := func(caseID string) evaluation.RunResult {
		return evaluation.RunResult{DatasetCaseID: caseID, DimensionID: oid(1), Status: evaluation.ResultStatusPendingHuman}
	}
	runs.finish(runID, evaluation.RunStatusFinished, pending(oid(7)), pending(oid(8)))

	result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StatePending || result.PendingReason != "waiting for 2 human scores" {
		t.Fatalf("state %s reason %q", result.State, result.PendingReason)
	}
	// One score lands: the next read says one is left, and Pass settles the gate
	// once the last one is in.
	runs.finish(runID, evaluation.RunStatusFinished, ok(oid(7), oid(1), 90, met(true)), pending(oid(8)))
	result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.PendingReason != "waiting for 1 human score" {
		t.Fatalf("reason %q", result.PendingReason)
	}
	runs.finish(runID, evaluation.RunStatusFinished, ok(oid(7), oid(1), 90, met(true)), ok(oid(8), oid(1), 80, met(true)))
	passed, err := gate.Pass(context.Background())
	if err != nil || passed.Settled != 1 {
		t.Fatalf("pass settled %d: %v", passed.Settled, err)
	}
	if result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id); result.State != StatePassed || result.PendingReason != "" {
		t.Fatalf("state %s reason %q", result.State, result.PendingReason)
	}
}

// A run that errored or was cancelled fails the gate. Pending human rows of
// another run of the gate must not keep it waiting.
func TestFailedRunDoesNotWaitForHumanScoresOfAnotherRun(t *testing.T) {
	gate, store, runs, _ := newTestGate(t)
	store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true, Criteria: []Criterion{threshold(oid(1), 50)}}}
	release := objectids.V4FromTestNumber[objectids.ReleaseID](5)
	id, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), &release)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	candidate, baseline := result.Runs[0], result.Runs[1]
	runs.finish(baseline.EvalRunID.String(), evaluation.RunStatusErrored)
	runs.finish(candidate.EvalRunID.String(), evaluation.RunStatusFinished,
		evaluation.RunResult{DatasetCaseID: oid(7), DimensionID: oid(1), Status: evaluation.ResultStatusPendingHuman})

	result, _ = gate.Result(context.Background(), objectids.ProjectIDFromTestNumber(1), id)
	if result.State != StateFailed {
		t.Fatalf("state = %s, want failed: the errored run decides", result.State)
	}
}

// Maintenance holds back the scheduled gates and still settles finished ones.
func TestPassStartsNoScheduledGateWhilePaused(t *testing.T) {
	for name, test := range map[string]struct {
		paused  bool
		err     error
		started int
	}{
		"running":    {started: 1},
		"paused":     {paused: true},
		"unreadable": {err: errors.New("unreadable")},
	} {
		gate, store, runs, starter := newTestGate(t)
		store.suites = []SuiteConfig{{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}}
		head := store.releases[objectids.V4FromTestNumber[objectids.ReleaseID](5)]
		store.head = &head
		pending, err := gate.StartGate(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(30), nil)
		if err != nil {
			t.Fatal(err)
		}
		runs.finish(oid(100), evaluation.RunStatusErrored)
		store.due = []ScheduledDue{{TenantProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), ReleaseID: objectids.V4FromTestNumber[objectids.ReleaseID](5)}}
		gate.WithPause(func(context.Context) (bool, error) { return test.paused, test.err })

		result, err := gate.Pass(context.Background())
		if !errors.Is(err, test.err) || result.Started != test.started || result.Paused != test.paused {
			t.Errorf("%s: pass = %+v, %v", name, result, err)
		}
		if len(starter.started) != 1+test.started || store.gates[pending].State != StateFailed {
			t.Errorf("%s: %d runs, pending gate %s", name, len(starter.started), store.gates[pending].State)
		}
	}
}
