package agentmonitoring

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// fakeSession is a reader over a fixed sample. It counts reads; a refused path
// must leave the count at zero.
type fakeSession struct {
	store *fakeStore
}

func (s fakeSession) Read(_ context.Context, consent Consent, _ Request) (Sample, error) {
	s.store.reads++
	if err := consent.Allows(); err != nil {
		return Sample{}, err
	}
	if s.store.refuse != "" {
		return Sample{Counts: s.store.refusedCounts}, &Refusal{Code: s.store.refuse}
	}
	return Sample{Turns: s.store.turns, Counts: Counts{Eligible: len(s.store.turns), AfterConversationCap: len(s.store.turns), AfterUserCap: len(s.store.turns), Sampled: len(s.store.turns)}}, nil
}

func (s fakeSession) Close(context.Context) error {
	s.store.closed++
	return nil
}

type fakeStore struct {
	turns      []Turn
	judged     int
	running    bool
	startCalls int
	previous   *float64
	opened     int
	reads      int
	closed     int
	// finishErrs is ctx.Err() of every FinishRun: a run's end is written with a
	// context that is still alive.
	finishErrs []error
	abandoned  int
	started    []NewRun
	results    []TurnResult
	ends       []RunEnd
	reasons    []string
	onResults  func() // runs after a batch is stored
	// refuse makes the read answer this refusal with refusedCounts.
	refuse        faults.Code
	refusedCounts Counts
}

func (s *fakeStore) OpenReader(context.Context, objectids.ProjectID) (ReaderSession, error) {
	s.opened++
	return fakeSession{store: s}, nil
}
func (s *fakeStore) PreviousHeadline(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (*float64, error) {
	return s.previous, nil
}
func (s *fakeStore) StartRun(_ context.Context, run NewRun) (StartedRun, error) {
	s.startCalls++
	if s.running {
		return StartedRun{}, ErrRunInProgress
	}
	room := run.DailyCap - s.judged
	if room <= 0 {
		return StartedRun{}, ErrDailyCap
	}
	s.started = append(s.started, run)
	return StartedRun{ID: objectids.ObjectIDFromTestNumber(uint64(len(s.started))), Reserved: min(run.Want, room)}, nil
}
func (s *fakeStore) AddResults(_ context.Context, _ objectids.ProjectID, _ objectids.ObjectID, results []TurnResult) error {
	s.results = append(s.results, results...)
	if s.onResults != nil {
		s.onResults()
	}
	return nil
}
func (s *fakeStore) SettleAbandoned(context.Context, objectids.ProjectID, time.Time) (int, error) {
	s.abandoned++
	return 0, nil
}
func (s *fakeStore) FinishRun(ctx context.Context, _ objectids.ProjectID, _ objectids.ObjectID, end RunEnd) error {
	s.finishErrs = append(s.finishErrs, ctx.Err())
	s.ends = append(s.ends, end)
	return nil
}
func (s *fakeStore) SetReason(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, reason string) error {
	s.reasons = append(s.reasons, reason)
	return nil
}

type fakeAuditor struct {
	reads  []RunReadEvent
	failed bool
	// readsAtAudit is how many texts the store had read when the event was
	// written; it must be zero: the event comes first.
	store        *fakeStore
	readsAtAudit int
}

func (a *fakeAuditor) RunRead(_ context.Context, e RunReadEvent) error {
	a.readsAtAudit = a.store.reads
	if a.failed {
		return errors.New("the audit chain is unavailable")
	}
	a.reads = append(a.reads, e)
	return nil
}
func (a *fakeAuditor) TurnViewed(context.Context, TurnViewEvent) error { return nil }

type recordingJudge struct {
	prompts  []string
	billing  []Billing
	score    float64
	failFrom int // 1-based call number from which the judge returns budget exhausted; 0 never
	// answer replaces the well-formed answer when set; onCall runs before each call.
	answer string
	onCall func(ctx context.Context) error
}

func (j *recordingJudge) Complete(ctx context.Context, prompt string) (string, error) {
	j.prompts = append(j.prompts, prompt)
	billing, _ := BillingFrom(ctx)
	j.billing = append(j.billing, billing)
	if j.onCall != nil {
		if err := j.onCall(ctx); err != nil {
			return "", err
		}
	}
	if j.failFrom > 0 && len(j.prompts) >= j.failFrom {
		return "", ErrBudgetExhausted
	}
	if j.answer != "" {
		return j.answer, nil
	}
	return fmt.Sprintf(`{"score": %v, "reason": "fine"}`, j.score), nil
}

func makeTurns(n int) []Turn {
	turns := make([]Turn, n)
	for i := range turns {
		turns[i] = Turn{
			ConversationID: objectids.ConversationIDFromTestNumber(uint64(int64(i + 1))), ConversationUUID: fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1),
			QuestionGroupUUID: fmt.Sprintf("00000000-0000-0000-0001-%012d", i+1), ResponseGroupUUID: fmt.Sprintf("00000000-0000-0000-0002-%012d", i+1),
			Label: "User 1", Question: fmt.Sprintf("Q%d", i), Answer: fmt.Sprintf("A%d", i), AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(9),
		}
	}
	return turns
}

// runnerFixture wires a runner over a switch and a consent that the test can
// change between batches.
type runnerFixture struct {
	settings *stubSettings
	consents *stubConsents
	store    *fakeStore
	judge    *recordingJudge
	runner   *Runner
	auditor  *fakeAuditor
	// lost makes the actor check refuse from that call on (0: never).
	lost       int
	actorCalls int
}

func (f *runnerFixture) actorOK(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) {
	f.actorCalls++
	return f.lost <= 0 || f.actorCalls < f.lost, nil
}

func newRunnerFixture(t *testing.T, turns int) *runnerFixture {
	t.Helper()
	settings := onSettings()
	settings.settings.Caps.MinTurns = 3
	settings.settings.Caps.MaxJudgedTurnsPerProjectPerDay = 500
	consents := &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), State: "granted", DecidedBy: objectids.UserIDFromTestNumber(7), DecidedAt: testNow.Add(-time.Hour)}}
	gate, err := NewGate(settings, consents)
	if err != nil {
		t.Fatal(err)
	}
	f := &runnerFixture{settings: settings, consents: consents, store: &fakeStore{turns: makeTurns(turns)}, judge: &recordingJudge{score: 90}}
	f.auditor = &fakeAuditor{store: f.store}
	f.runner, err = NewRunner(gate, f.store, f.judge, f.auditor, f.actorOK)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func runRequest(mode, trigger string) RunRequest {
	return RunRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: mode, Trigger: trigger, Actor: objectids.UserIDFromTestNumber(7),
		Dimensions: []RunDimension{{Dimension: Dimension{ID: objectids.ObjectIDFromTestNumber(1), Name: "Helpful", Rubric: "r"}, Target: 70}},
	}
}

// The same rule holds on every path that starts a run: the schedule, a person's
// start and a retry. Without the project's consent nothing is read and no judge
// call is made.
func TestNoConsentNoReadOnEveryPath(t *testing.T) {
	for _, withdrawn := range []string{"never decided", "revoked", "granted before the switch was last turned on", "switch off"} {
		for _, trigger := range []string{TriggerScheduled, TriggerOnDemand, "retry"} {
			t.Run(withdrawn+"/"+trigger, func(t *testing.T) {
				f := newRunnerFixture(t, 12)
				switch withdrawn {
				case "never decided":
					f.consents.found = false
				case "revoked":
					f.consents.record.State = "revoked"
				case "granted before the switch was last turned on":
					f.consents.record.DecidedAt = testNow.Add(-72 * time.Hour)
				case "switch off":
					f.settings.settings.Enabled = false
				}
				path := trigger
				if path == "retry" {
					// A retry is the same call again, as the on demand start of the
					// same agent; it has no path of its own.
					path = TriggerOnDemand
				}
				for range 2 {
					result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, path))
					if err != nil || result.NotEvaluated == "" || result.RunID != (objectids.ObjectID{}) {
						t.Fatalf("result = %+v err = %v", result, err)
					}
				}
				if f.store.opened != 0 || f.store.reads != 0 || len(f.judge.prompts) != 0 || f.store.startCalls != 0 {
					t.Fatalf("opened %d reads %d judge calls %d starts %d: a refused run reads and judges nothing",
						f.store.opened, f.store.reads, len(f.judge.prompts), f.store.startCalls)
				}
			})
		}
	}
}

func TestAGateThatCannotBeReadIsClosed(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.consents.err = errors.New("the consent table is unreachable")
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonConsentMissing || f.store.reads != 0 || len(f.judge.prompts) != 0 {
		t.Fatalf("result = %+v err = %v reads = %d", result, err, f.store.reads)
	}
}

// A consent withdrawn while a run is judging stops it at the next batch: nothing
// of that batch is judged.
func TestWithdrawingTheConsentStopsARunningRunAtTheNextBatch(t *testing.T) {
	f := newRunnerFixture(t, 4*BatchSize)
	f.store.onResults = func() {
		if len(f.store.results) == BatchSize {
			f.consents.record.State = "revoked"
		}
	}
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != RunCancelled || len(f.store.ends) != 1 || f.store.ends[0].ErrorCode != ErrorConsentRevoked {
		t.Fatalf("result = %+v ends = %+v", result, f.store.ends)
	}
	if len(f.judge.prompts) != BatchSize {
		t.Fatalf("the judge was called %d times; only the first batch of %d was allowed", len(f.judge.prompts), BatchSize)
	}
	if f.store.ends[0].Outcome != "" || f.store.ends[0].Headline != nil {
		t.Fatalf("a stopped run has no outcome: %+v", f.store.ends[0])
	}
}

// A database error while the consent is read between two batches stops the run
// too, with a code that says the read failed: it is not a withdrawal and is not
// reported as one.
func TestAFailedConsentReadBetweenBatchesStopsTheRunWithItsOwnCode(t *testing.T) {
	f := newRunnerFixture(t, 4*BatchSize)
	f.store.onResults = func() {
		if len(f.store.results) == BatchSize {
			f.consents.err = errors.New("connection reset")
		}
	}
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != RunErrored || len(f.store.ends) != 1 || f.store.ends[0].ErrorCode != ErrorConsentCheckFailed {
		t.Fatalf("result = %+v ends = %+v", result, f.store.ends)
	}
	if len(f.judge.prompts) != BatchSize {
		t.Fatalf("the judge was called %d times after a failed consent read", len(f.judge.prompts))
	}
}

func TestTheDailyCapStopsTheRunAndTrimsTheSample(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.settings.settings.Caps.MaxJudgedTurnsPerProjectPerDay = 50
	f.store.judged = 50
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonDailyCap || f.store.reads != 0 || len(f.judge.prompts) != 0 {
		t.Fatalf("at the cap: %+v err = %v reads = %d", result, err, f.store.reads)
	}
	f.store.judged = 47
	result, err = f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.Status != RunFinished || result.Judged != 3 || len(f.judge.prompts) != 3 {
		t.Fatalf("three turns of room: %+v err = %v judge calls = %d", result, err, len(f.judge.prompts))
	}
}

func TestHybridFallsBackOnlyWhereALiveSourceExists(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.consents.found = false
	result, err := f.runner.Run(t.Context(), runRequest(ModeHybrid, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonNoLiveSource || result.Fallback != "" {
		t.Fatalf("no live source: %+v err = %v", result, err)
	}
	f.runner.Live = liveStub{started: true}
	result, err = f.runner.Run(t.Context(), runRequest(ModeHybrid, TriggerScheduled))
	if err != nil || result.Fallback != "live" || result.FallbackReason != ReasonConsentMissing || f.store.reads != 0 {
		t.Fatalf("live source: %+v err = %v reads = %d", result, err, f.store.reads)
	}
	// History has no fallback: it is Not Evaluated with the reason itself.
	result, err = f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonConsentMissing {
		t.Fatalf("history: %+v err = %v", result, err)
	}
}

func TestAThinSampleIsNotEvaluatedAndMakesNoRun(t *testing.T) {
	f := newRunnerFixture(t, 2)
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonHistoryTooThin || len(f.judge.prompts) != 0 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if len(f.store.ends) != 1 || f.store.ends[0].Reason != ReasonHistoryTooThin || f.store.ends[0].Judged != 0 {
		t.Fatalf("a thin sample ends its run with the reason and nothing judged: %+v", f.store.ends)
	}
}

// Masking can leave too few turns although enough were sampled. That is a thin
// history, with its numbers, and not a failure of the judge.
func TestAHistoryThatMaskingMadeTooThinKeepsItsCounts(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.store.refuse = faults.MonitoringHistoryTooThin
	f.store.refusedCounts = Counts{Eligible: 12, AfterConversationCap: 9, AfterUserCap: 8, Sampled: 8, Unmaskable: 7}
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonHistoryTooThin || len(f.judge.prompts) != 0 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if len(f.store.ends) != 1 {
		t.Fatalf("ends = %+v", f.store.ends)
	}
	end := f.store.ends[0]
	if end.Status != RunFinished || end.Reason != ReasonHistoryTooThin || end.ErrorCode != "" || end.Counts != f.store.refusedCounts {
		t.Fatalf("end = %+v, want finished, history_too_thin and the counts of the read", end)
	}
}

// The platform switch that goes off is a refusal, at the read and between two
// batches: the run is cancelled with its own code.
func TestThePlatformSwitchedOffDuringARunIsARefusal(t *testing.T) {
	for name, arrange := range map[string]func(*runnerFixture){
		"at the read": func(f *runnerFixture) { f.store.refuse = faults.MonitoringPlatformDisabled },
		"between batches": func(f *runnerFixture) {
			f.store.onResults = func() { f.settings.settings.Enabled = false }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRunnerFixture(t, 4*BatchSize)
			arrange(f)
			if _, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled)); err != nil {
				t.Fatal(err)
			}
			if len(f.store.ends) != 1 || f.store.ends[0].Status != RunCancelled || f.store.ends[0].ErrorCode != ErrorPlatformDisabled {
				t.Fatalf("ends = %+v, want cancelled with platform_disabled", f.store.ends)
			}
		})
	}
}

// Every judge call is made for the watched project as the run's actor, and a
// refusal for the project's budget ends the run at once and keeps what was
// judged.
func TestJudgeCallsAreBilledToTheProjectAndStopAtItsBudget(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.judge.failFrom = 7
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != RunErrored || f.store.ends[0].ErrorCode != ErrorBudgetExhausted {
		t.Fatalf("result = %+v ends = %+v", result, f.store.ends)
	}
	if len(f.judge.prompts) != 7 {
		t.Fatalf("the judge was called %d times after a refusal at call 7", len(f.judge.prompts))
	}
	for i, billing := range f.judge.billing {
		if billing != (Billing{ProjectID: objectids.ProjectIDFromTestNumber(1), Actor: objectids.UserIDFromTestNumber(7)}) {
			t.Fatalf("call %d billed %+v", i+1, billing)
		}
	}
	if len(f.store.results) != 6 || f.store.ends[0].Judged != 6 {
		t.Fatalf("the six judged turns are kept: results %d judged %d", len(f.store.results), f.store.ends[0].Judged)
	}
	if f.store.ends[0].Outcome != "" {
		t.Fatalf("an errored run has no outcome: %+v", f.store.ends[0])
	}
}

func TestTheJudgeRefusesACallWithNoOneToBill(t *testing.T) {
	if _, ok := BillingFrom(context.Background()); ok {
		t.Fatal("a bare context names a billing target")
	}
	if _, ok := BillingFrom(ContextWithBilling(context.Background(), Billing{ProjectID: objectids.ProjectIDFromTestNumber(1)})); ok {
		t.Fatal("a target with no actor is billable")
	}
}

func TestOutcomeFollowsTheTargetsAndTheDrop(t *testing.T) {
	cases := []struct {
		name     string
		score    float64
		target   float64
		previous *float64
		want     string
	}{
		{"meets the target", 90, 70, nil, OutcomePassed},
		{"misses the target", 60, 70, nil, OutcomeFailed},
		{"fell ten points, meets the target", 80, 70, ptr(91), OutcomeWarning},
		{"fell nine points", 82, 70, ptr(91), OutcomePassed},
		{"misses the target and fell", 60, 70, ptr(91), OutcomeFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRunnerFixture(t, 12)
			f.judge.score = c.score
			f.store.previous = c.previous
			req := runRequest(ModeHistory, TriggerScheduled)
			req.Dimensions[0].Target = c.target
			result, err := f.runner.Run(t.Context(), req)
			if err != nil || result.Outcome != c.want || result.Status != RunFinished {
				t.Fatalf("result = %+v err = %v", result, err)
			}
			if got := f.store.ends[0].Headline; got == nil || *got != c.score {
				t.Fatalf("headline = %v", got)
			}
		})
	}
}

// The prompt holds the masked text of the turn and the stored result has no
// field for any text but the capped rationale: a value the judge repeats is
// masked again before it is stored.
func TestARationaleThatRepeatsAValueIsMaskedBeforeItIsStored(t *testing.T) {
	f := newRunnerFixture(t, 4)
	f.judge = &recordingJudge{}
	gate := f.runner.gate
	var err error
	f.runner, err = NewRunner(gate, f.store, judgeFunc(func(ctx context.Context, prompt string) (string, error) {
		return `{"score": 88, "reason": "The user (ana.k@acme-corp.io) asked about 4111 1111 1111 1111."}`, nil
	}), f.auditor, f.actorOK)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled)); err != nil {
		t.Fatal(err)
	}
	for _, result := range f.store.results {
		if strings.Contains(result.Rationale, "ana.k@acme-corp.io") || strings.Contains(result.Rationale, "4111") {
			t.Fatalf("a stored rationale holds a value: %q", result.Rationale)
		}
	}
}

type judgeFunc func(context.Context, string) (string, error)

func (f judgeFunc) Complete(ctx context.Context, prompt string) (string, error) {
	return f(ctx, prompt)
}

func ptr(v float64) *float64 { return &v }

func TestALiveAgentHasNoMonitoringRun(t *testing.T) {
	f := newRunnerFixture(t, 12)
	if _, err := f.runner.Run(t.Context(), runRequest(ModeLive, TriggerScheduled)); err == nil {
		t.Fatal("a live agent started a monitoring run")
	}
	if f.store.opened != 0 {
		t.Fatal("a live agent read a chat")
	}
}

// The read event is written before anything is read, and a run whose event
// cannot be written reads nothing.
func TestTheReadIsAuditedFirstAndNothingIsReadWithoutTheEvent(t *testing.T) {
	f := newRunnerFixture(t, 12)
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.Status != RunFinished {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if len(f.auditor.reads) != 1 || f.auditor.readsAtAudit != 0 {
		t.Fatalf("events %+v, reads before the event %d", f.auditor.reads, f.auditor.readsAtAudit)
	}
	if got := f.auditor.reads[0]; got != (RunReadEvent{ProjectID: objectids.ProjectIDFromTestNumber(1), RunID: objectids.ObjectIDFromTestNumber(1), Actor: objectids.UserIDFromTestNumber(7), ConsentID: objectids.V4FromTestNumber[objectids.ObjectID](3), Mode: ModeHistory}) {
		t.Fatalf("event = %+v", got)
	}

	g := newRunnerFixture(t, 12)
	g.auditor.failed = true
	result, err = g.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.Status != RunErrored || g.store.reads != 0 || len(g.judge.prompts) != 0 {
		t.Fatalf("a failed audit: %+v err = %v reads = %d", result, err, g.store.reads)
	}
	if len(g.store.ends) != 1 || g.store.ends[0].ErrorCode != ErrorAuditFailed {
		t.Fatalf("ends = %+v", g.store.ends)
	}
}

// A second start of an agent that is already running reads nothing and judges
// nothing, and a project at its cap starts nothing.
func TestASecondStartOfARunningAgentDoesNothing(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.store.running = true
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.Status != RunRunning || result.RunID != (objectids.ObjectID{}) {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if f.store.reads != 0 || len(f.judge.prompts) != 0 || len(f.auditor.reads) != 0 || len(f.store.ends) != 0 {
		t.Fatalf("reads %d judge calls %d events %d", f.store.reads, len(f.judge.prompts), len(f.auditor.reads))
	}
}

type liveStub struct {
	started bool
	err     error
	calls   *[]RunRequest
}

func (l liveStub) StartLive(_ context.Context, req RunRequest, _ string) (bool, error) {
	if l.calls != nil {
		*l.calls = append(*l.calls, req)
	}
	return l.started, l.err
}

// An actor who is gone, suspended or no longer allowed starts no run, reads
// nothing and is charged nothing; one lost between two batches stops the run at
// the next batch and keeps what was already judged.
func TestAnActorWhoLostAccessIsNeverChargedAndStopsARunningRun(t *testing.T) {
	f := newRunnerFixture(t, 12)
	f.lost = 1
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.NotEvaluated != ReasonActorLostAccess || f.store.reads != 0 || len(f.judge.prompts) != 0 || len(f.store.started) != 0 {
		t.Fatalf("result = %+v err = %v reads %d judge calls %d", result, err, f.store.reads, len(f.judge.prompts))
	}
	g := newRunnerFixture(t, 12)
	g.lost = 3 // the start and the first batch pass, the second batch does not
	result, err = g.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled))
	if err != nil || result.Status != RunCancelled || len(g.store.ends) != 1 || g.store.ends[0].ErrorCode != ErrorActorLostAccess {
		t.Fatalf("result = %+v err = %v ends = %+v", result, err, g.store.ends)
	}
	if got := len(g.judge.prompts); got != BatchSize {
		t.Fatalf("judge calls = %d, want one batch of %d", got, BatchSize)
	}
	if last(g.store.reasons) != ReasonActorLostAccess {
		t.Fatalf("reasons = %v", g.store.reasons)
	}
}

// The turns are in memory after the read, so the read's connection goes back to
// the pool before the first judge call: a judge call can take minutes and a
// transaction held across it pins one connection per run.
func TestTheReaderIsReleasedBeforeTheFirstJudgeCall(t *testing.T) {
	f := newRunnerFixture(t, 6)
	f.judge.onCall = func(context.Context) error {
		if f.store.closed != 1 {
			t.Errorf("the reader was closed %d times at a judge call, want 1", f.store.closed)
		}
		return nil
	}
	if _, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerScheduled)); err != nil {
		t.Fatal(err)
	}
	if len(f.judge.prompts) == 0 || f.store.closed != 1 {
		t.Fatalf("judge calls %d, reader closed %d times", len(f.judge.prompts), f.store.closed)
	}
}

// A judge answer that does not parse was paid for: the turn counts as judged and
// against the day's cap, so a model that never answers in shape cannot make the
// cap read zero while a Run now loop spends.
func TestAnAnswerThatDoesNotParseCountsAgainstTheDay(t *testing.T) {
	f := newRunnerFixture(t, 6)
	f.judge.answer = "I cannot answer in JSON."
	result, err := f.runner.Run(t.Context(), runRequest(ModeHistory, TriggerOnDemand))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.judge.prompts) != 6 || result.Judged != 6 || len(f.store.ends) != 1 || f.store.ends[0].Judged != 6 {
		t.Fatalf("judge calls %d, result %+v, ends %+v", len(f.judge.prompts), result, f.store.ends)
	}
	if f.store.ends[0].Headline != nil {
		t.Fatalf("nothing scored, so there is no headline: %+v", f.store.ends[0])
	}
}

// The end of a run is written even when the caller has gone away (a closed
// request, a shutdown): a run whose end could not be written would hold its
// agent's one running slot.
func TestARunWhoseCallerWentAwayStillEnds(t *testing.T) {
	f := newRunnerFixture(t, 12)
	ctx, cancel := context.WithCancel(t.Context())
	f.judge.onCall = func(ctx context.Context) error {
		cancel()
		return ctx.Err()
	}
	result, err := f.runner.Run(ctx, runRequest(ModeHistory, TriggerOnDemand))
	if err != nil {
		t.Fatalf("err = %v, result = %+v", err, result)
	}
	if len(f.store.ends) != 1 || f.store.ends[0].Status != RunErrored {
		t.Fatalf("ends = %+v", f.store.ends)
	}
	if f.store.finishErrs[0] != nil {
		t.Fatalf("the end was written with a cancelled context: %v", f.store.finishErrs[0])
	}
}
