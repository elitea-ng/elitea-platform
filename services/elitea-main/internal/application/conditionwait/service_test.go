package conditionwait

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

const (
	shaA = "0123456789abcdef0123456789abcdef01234567"
	shaB = "fedcba9876543210fedcba9876543210fedcba98"
)

// fakeGitHub is GitHub's answers in process; every read is counted.
type fakeGitHub struct {
	mu        sync.Mutex
	opens     int
	snapshots int
	pulls     int
	rulesets  int
	head      string
	runs      []externalwait.CheckRun
	required  []string
	err       error
	openErr   error
	// tokenOpens counts governed sessions and records what each was opened
	// with: the broker's token and the repository it was released for.
	tokenOpens []tokenOpen
	// revoked are the tokens revoked without a session.
	revoked []string
}

type tokenOpen struct {
	token, repository string
	revoke            bool
}

func (f *fakeGitHub) OpenWithToken(_ context.Context, _ objectids.ProjectID, _ *url.URL, repository, token string, _ time.Time, revoke bool) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenOpens = append(f.tokenOpens, tokenOpen{token: token, repository: repository, revoke: revoke})
	if f.openErr != nil {
		return nil, f.openErr
	}
	return &fakeSession{f}, nil
}

func (f *fakeGitHub) RevokeToken(_ context.Context, _ *url.URL, token string, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, token)
}

func (f *fakeGitHub) Open(context.Context, objectids.ProjectID, githubci.Source, string) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens++
	if f.openErr != nil {
		return nil, f.openErr
	}
	return &fakeSession{f}, nil
}

type fakeSession struct{ f *fakeGitHub }

func (s *fakeSession) PullRequest(context.Context, int64, string) (githubci.PullHead, githubci.Answer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.pulls++
	if s.f.err != nil {
		return githubci.PullHead{}, githubci.Answer{}, s.f.err
	}
	return githubci.PullHead{SHA: s.f.head, BaseBranch: "main"}, githubci.Answer{}, nil
}

func (s *fakeSession) Commit(context.Context, string) (string, githubci.Answer, error) {
	return s.f.head, githubci.Answer{}, nil
}

func (s *fakeSession) RequiredChecks(context.Context, string) ([]string, githubci.Answer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.rulesets++
	return s.f.required, githubci.Answer{}, nil
}

func (s *fakeSession) Snapshot(_ context.Context, sha string, _ githubci.ETags, _ *externalwait.Snapshot) (externalwait.Snapshot, githubci.ETags, githubci.Answer, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.snapshots++
	if s.f.err != nil {
		return externalwait.Snapshot{}, nil, githubci.Answer{}, s.f.err
	}
	return externalwait.Snapshot{SHA: sha, CheckRuns: append([]externalwait.CheckRun(nil), s.f.runs...)},
		githubci.ETags{"status": `"e"`}, githubci.Answer{}, nil
}

func (s *fakeSession) Close() {}

// memoryStore keeps targets and waits in memory.
type memoryStore struct {
	mu        sync.Mutex
	inserted  []NewWait
	targets   []Target
	records   []PollRecord
	decisions []Decision
	cancelled map[string]string
	timedOut  []TimedOut
	refusals  []string
	refuse    string
	budget    externalwait.Budget
	sweepErr  error
	limitAsks int
}

func (m *memoryStore) InsertWait(_ context.Context, wait NewWait) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse != "" {
		return m.refuse, nil
	}
	m.inserted = append(m.inserted, wait)
	return "", nil
}

// WaitLimitRefusal answers the configured refusal without writing, and counts
// the asks.
func (m *memoryStore) WaitLimitRefusal(context.Context, RunContext, int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limitAsks++
	return m.refuse, nil
}

func (m *memoryStore) RecordRefusal(_ context.Context, _ RunContext, _ objectids.ToolkitID, _ string, _ string, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refusals = append(m.refusals, reason)
	return nil
}

func (m *memoryStore) Sweep(context.Context, time.Time, int) ([]TimedOut, error) {
	if m.sweepErr != nil {
		return nil, m.sweepErr
	}
	out := m.timedOut
	m.timedOut = nil
	return out, nil
}

func (m *memoryStore) ClaimTargets(context.Context, time.Time, int, time.Duration) ([]Target, error) {
	out := m.targets
	m.targets = nil
	return out, nil
}

func (m *memoryStore) RecordPoll(_ context.Context, record PollRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, record)
	m.budget = record.Budget
	return nil
}

func (m *memoryStore) Decide(_ context.Context, decision Decision) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, earlier := range m.decisions {
		if earlier.WaitID == decision.WaitID {
			return false, nil
		}
	}
	m.decisions = append(m.decisions, decision)
	return true, nil
}

func (m *memoryStore) Cancel(_ context.Context, waitID, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelled == nil {
		m.cancelled = map[string]string{}
	}
	m.cancelled[waitID] = reason
	return nil
}

func (m *memoryStore) EndChainAtDeadline(context.Context, string) error { return nil }

func (m *memoryStore) ReadBudget(context.Context, string) (externalwait.Budget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.budget, nil
}

type fixedToolkits struct {
	source githubci.Source
	err    error
}

type failingToolkits struct{ err error }

func (t failingToolkits) Toolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (Toolkit, error) {
	return Toolkit{}, t.err
}

func (t fixedToolkits) Toolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (Toolkit, error) {
	return Toolkit{ID: objectids.ToolkitIDFromTestNumber(7), Type: "github", Source: t.source}, t.err
}

type fixedSettings struct{ settings externalwait.Settings }

type suspendAll struct{ on bool }

type pollerState struct {
	running bool
}

func (p *pollerState) PollerRunning(context.Context) (bool, error) { return p.running, nil }

type kicks struct{ n int }

func (k *kicks) Kick() { k.n++ }

func tokenSource(t *testing.T) githubci.Source {
	t.Helper()
	source, err := githubci.SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "t"}})
	if err != nil {
		t.Fatal(err)
	}
	return source
}

type harness struct {
	service  *Service
	store    *memoryStore
	github   *fakeGitHub
	kicks    *kicks
	now      time.Time
	settings *fixedSettings
	suspend  *suspendAll
	poller   *pollerState
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{store: &memoryStore{}, github: &fakeGitHub{head: shaA}, kicks: &kicks{},
		now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), settings: &fixedSettings{externalwait.DefaultSettings()},
		suspend: &suspendAll{}, poller: &pollerState{running: true}}
	service, err := NewService(Config{Store: h.store, Poller: h.poller, Toolkits: fixedToolkits{source: tokenSource(t)}, GitHub: h.github,
		Suspensions: h.suspend, Settings: h.settings, Resumes: h.kicks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return h.now }, Draw: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	h.service = service
	return h
}

// The settings and suspension holders are read through pointers.
func (s *fixedSettings) Get(context.Context) (externalwait.Settings, error) { return s.settings, nil }
func (s *suspendAll) Check(context.Context, safety.Subject) error {
	if s.on {
		return &safety.SuspendedError{}
	}
	return nil
}

func run() RunContext {
	return RunContext{ExecutionID: strings.Repeat("a", 32), Generation: 1, ProjectID: objectids.ProjectIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(9),
		ConversationUUID: "11111111-1111-4111-8111-111111111111", ResponseMessageID: "22222222-2222-4222-8222-222222222222"}
}

func admit(t *testing.T, h *harness, spec string) AdmitResult {
	t.Helper()
	result, err := h.service.Admit(context.Background(), AdmitRequest{Run: run(), ToolkitID: objectids.ToolkitIDFromTestNumber(7), ToolCallID: "call-1",
		ConditionType: externalwait.ConditionCIChecksCompleted, Spec: []byte(spec)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAdmitAnswersAFinishedCIAtOnce(t *testing.T) {
	h := newHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "completed", Conclusion: "success"}}
	result := admit(t, h, `{"pr_number":5}`)
	if result.Outcome != OutcomeFinished || len(h.store.inserted) != 0 || !strings.Contains(string(result.Result), `"status":"completed"`) {
		t.Fatalf("result = %+v %s", result, result.Result)
	}
}

func TestAdmitParksAPendingCIAndLowersTheTimeout(t *testing.T) {
	h := newHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	result := admit(t, h, `{"pr_number":5,"timeout_minutes":900}`)
	if result.Outcome != OutcomeAdmitted || result.WaitID == "" || len(h.store.inserted) != 1 {
		t.Fatalf("result = %+v", result)
	}
	wait := h.store.inserted[0]
	if !wait.TimeoutLowered || !wait.WaitUntil.Equal(h.now.Add(360*time.Minute)) || wait.Target.SHA != shaA ||
		wait.Target.CredentialKey != "toolkit:"+objectids.ProjectIDFromTestNumber(3).String()+":"+objectids.ToolkitIDFromTestNumber(7).String() || !wait.Target.NextPollAt.Equal(h.now.Add(time.Minute)) {
		t.Fatalf("wait = %+v", wait)
	}
}

func TestAdmitRefusals(t *testing.T) {
	h := newHarness(t)
	h.settings.settings.Enabled = false
	if result := admit(t, h, `{"pr_number":5}`); result.Reason != externalwait.RefusalDisabled {
		t.Fatalf("disabled: %+v", result)
	}
	h.settings.settings.Enabled = true
	h.store.refuse = externalwait.RefusalTooManyWaits
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
	if result := admit(t, h, `{"pr_number":5}`); result.Reason != externalwait.RefusalTooManyWaits ||
		!strings.Contains(string(result.Result), "run.external_wait.too_many_waits") {
		t.Fatalf("cap: %+v %s", result, result.Result)
	}
	h.store.refuse = ""
	h.suspend.on = true
	opens := h.github.opens
	if result := admit(t, h, `{"pr_number":5}`); result.Reason != externalwait.RefusalSuspended || h.github.opens != opens {
		t.Fatalf("suspended: %+v", result)
	}
	h.suspend.on = false
	h.github.required = nil
	if result := admit(t, h, `{"pr_number":5,"required_only":true}`); result.Reason != externalwait.RefusalNoRequiredChecks {
		t.Fatalf("rulesets: %+v", result)
	}
	if len(h.store.refusals) != 4 {
		t.Fatalf("refusal audit events = %v", h.store.refusals)
	}
}

func armedTarget(waits ...TargetWait) Target {
	return Target{ID: "t1", Repository: "owner/name", SHA: shaA, Host: "api.github.com", CredentialKey: "toolkit:3:7",
		ProjectID: objectids.ProjectIDFromTestNumber(3), ToolkitID: objectids.ToolkitIDFromTestNumber(7), PollCount: 1, Waits: waits}
}

func targetWait(id string, spec externalwait.Spec, created time.Time) TargetWait {
	return TargetWait{WaitID: id, ProjectID: objectids.ProjectIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(9), Spec: spec, CreatedAt: created,
		WaitUntil: created.Add(3 * time.Hour), ToolkitID: objectids.ToolkitIDFromTestNumber(7)}
}

// TestPendingThenCompletedDecidesOnce: the first poll sees CI running, the
// second sees it done and decides the wait once, failures first.
func TestPendingThenCompletedDecidesOnce(t *testing.T) {
	h := newHarness(t)
	spec := externalwait.Spec{Repository: "owner/name", PRNumber: 5}
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "lint", Status: "in_progress"}}
	h.store.targets = []Target{armedTarget(targetWait("w1", spec, h.now))}
	if result, err := h.service.Pass(context.Background()); err != nil || result.Decided != 0 {
		t.Fatalf("pass 1 = %+v %v", result, err)
	}
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		{ID: 2, Name: "go-test", Status: "completed", Conclusion: "failure"}}
	h.store.targets = []Target{armedTarget(targetWait("w1", spec, h.now))}
	if result, err := h.service.Pass(context.Background()); err != nil || result.Decided != 1 || h.kicks.n != 1 {
		t.Fatalf("pass 2 = %+v %v", result, err)
	}
	h.store.targets = []Target{armedTarget(targetWait("w1", spec, h.now))}
	_, _ = h.service.Pass(context.Background())
	if len(h.store.decisions) != 1 {
		t.Fatalf("decided %d times", len(h.store.decisions))
	}
	var result struct {
		Status       string `json:"status"`
		Outcome      string `json:"outcome"`
		FirstFailure struct {
			Name string `json:"name"`
		} `json:"first_failure"`
	}
	if err := json.Unmarshal(h.store.decisions[0].Result, &result); err != nil || result.Status != "completed" ||
		result.Outcome != "failure" || result.FirstFailure.Name != "go-test" {
		t.Fatalf("result = %s", h.store.decisions[0].Result)
	}
}

// TestTenWaitsOnOneTargetMakeOnePoll: one poll serves every wait of a target.
func TestTenWaitsOnOneTargetMakeOnePoll(t *testing.T) {
	h := newHarness(t)
	var waits []TargetWait
	for i := 0; i < 10; i++ {
		waits = append(waits, targetWait(string(rune('a'+i)), externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))
	}
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
	h.store.targets = []Target{armedTarget(waits...)}
	if _, err := h.service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.github.snapshots != 1 || h.github.opens != 1 || len(h.store.records) != 1 || len(h.store.records[0].Summaries) != 10 {
		t.Fatalf("snapshots %d opens %d records %d", h.github.snapshots, h.github.opens, len(h.store.records))
	}
}

func TestRateLimitDelaysAndNeverFails(t *testing.T) {
	h := newHarness(t)
	reset := h.now.Add(20 * time.Minute)
	h.github.err = &githubci.RateLimitError{Until: reset}
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	result, err := h.service.Pass(context.Background())
	if err != nil || result.Decided != 0 || result.Delayed != 1 || len(h.store.decisions) != 0 {
		t.Fatalf("pass = %+v %v", result, err)
	}
	record := h.store.records[0]
	if record.NextPollAt.Before(reset) || !record.Budget.BlockedUntil.After(reset.Add(-time.Second)) {
		t.Fatalf("record = %+v", record)
	}
	// The budget holds the next pass without an outbound call.
	h.github.err = nil
	target := armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))
	target.Budget = record.Budget
	h.store.targets = []Target{target}
	opens := h.github.opens
	if result, _ := h.service.Pass(context.Background()); result.Delayed != 1 || h.github.opens != opens {
		t.Fatalf("blocked pass = %+v opens %d", result, h.github.opens)
	}
}

func TestThreeNotFoundInARowResumeUnavailableAndServerErrorsOnlyBackOff(t *testing.T) {
	h := newHarness(t)
	spec := externalwait.Spec{Repository: "owner/name", Ref: "main"}
	h.github.err = &githubci.HTTPError{Status: 404, Reason: externalwait.ReasonNotFound}
	streak := 0
	kind := ""
	for i := 0; i < 3; i++ {
		target := armedTarget(targetWait("w1", spec, h.now))
		target.ErrorKind, target.ErrorStreak = kind, streak
		h.store.targets = []Target{target}
		if _, err := h.service.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		last := h.store.records[len(h.store.records)-1]
		kind, streak = last.ErrorKind, last.ErrorStreak
	}
	if len(h.store.decisions) != 1 || !strings.Contains(string(h.store.decisions[0].Result), `"reason":"not_found"`) {
		t.Fatalf("decisions = %+v", h.store.decisions)
	}
	h2 := newHarness(t)
	h2.github.err = githubci.ErrTransient
	for i := 0; i < 6; i++ {
		target := armedTarget(targetWait("w1", spec, h2.now))
		if i > 0 {
			target.TransientStreak = h2.store.records[len(h2.store.records)-1].TransientStreak
		}
		h2.store.targets = []Target{target}
		_, _ = h2.service.Pass(context.Background())
		if gap := h2.store.records[len(h2.store.records)-1].NextPollAt.Sub(h2.now); gap > 15*time.Minute {
			t.Fatalf("backoff %v above 15 minutes", gap)
		}
	}
	if len(h2.store.decisions) != 0 {
		t.Fatal("a 5xx ended a wait")
	}
}

func TestPullRequestHeadMovedIsSuperseded(t *testing.T) {
	h := newHarness(t)
	h.github.head = shaB
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", PRNumber: 5}, h.now))}
	if _, err := h.service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.decisions) != 1 || !strings.Contains(string(h.store.decisions[0].Result), `"new_sha":"`+shaB+`"`) ||
		h.store.decisions[0].Status != externalwait.StatusSuperseded {
		t.Fatalf("decisions = %+v", h.store.decisions)
	}
}

func TestNoChecksForTenMinutes(t *testing.T) {
	h := newHarness(t)
	spec := externalwait.Spec{Repository: "owner/name", Ref: "main"}
	h.store.targets = []Target{armedTarget(targetWait("w1", spec, h.now.Add(-9*time.Minute)))}
	_, _ = h.service.Pass(context.Background())
	if len(h.store.decisions) != 0 {
		t.Fatal("no_checks before 10 minutes")
	}
	h.store.targets = []Target{armedTarget(targetWait("w1", spec, h.now.Add(-10*time.Minute)))}
	_, _ = h.service.Pass(context.Background())
	if len(h.store.decisions) != 1 || h.store.decisions[0].Status != externalwait.StatusNoChecks {
		t.Fatalf("decisions = %+v", h.store.decisions)
	}
}

func TestTimeoutDecidesWithTheLastStateAndChainDeadlineCancels(t *testing.T) {
	h := newHarness(t)
	spec := externalwait.Spec{Repository: "owner/name", Ref: "main", CheckNames: []string{"go-test", "never"}}
	h.store.timedOut = []TimedOut{
		{Wait: targetWait("w1", spec, h.now.Add(-3*time.Hour)), Repository: "owner/name", SHA: shaA, Host: "api.github.com",
			LastState: &externalwait.Snapshot{CheckRuns: []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}}},
		{Wait: targetWait("w2", spec, h.now.Add(-time.Hour)), ChainDeadline: true, ChainRoot: strings.Repeat("c", 32)},
	}
	if _, err := h.service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.decisions) != 1 || h.store.decisions[0].ResumedBy != externalwait.ResumedByTimeout ||
		!strings.Contains(string(h.store.decisions[0].Result), `"missing":["never"]`) {
		t.Fatalf("decisions = %+v %s", h.store.decisions, h.store.decisions[0].Result)
	}
	if h.store.cancelled["w2"] != externalwait.EndChainDeadline {
		t.Fatalf("cancelled = %v", h.store.cancelled)
	}
}

// TestSuspensionEndsTheWaitWithNoOutboundCall (A1.6).
func TestSuspensionEndsTheWaitWithNoOutboundCall(t *testing.T) {
	h := newHarness(t)
	h.suspend.on = true
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	if _, err := h.service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.store.cancelled["w1"] != externalwait.EndSuspended || h.github.opens != 0 || len(h.store.decisions) != 0 {
		t.Fatalf("cancelled %v opens %d", h.store.cancelled, h.github.opens)
	}
}

func TestEgressRefusedEndsUnavailable(t *testing.T) {
	h := newHarness(t)
	h.github.openErr = githubci.ErrEgressRefused
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	_, _ = h.service.Pass(context.Background())
	if len(h.store.decisions) != 1 || !strings.Contains(string(h.store.decisions[0].Result), `"reason":"egress_refused"`) {
		t.Fatalf("decisions = %+v", h.store.decisions)
	}
}

// TestNoPollerRefusesEveryWait: a deployment where no poller runs, or where
// an operator switched it off, refuses the wait at once and never parks a
// run nothing would resume.
func TestNoPollerRefusesEveryWait(t *testing.T) {
	h := newHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
	h.poller.running = false
	if result := admit(t, h, `{"pr_number":5}`); result.Outcome != OutcomeRefused ||
		result.Reason != externalwait.RefusalPollerUnavailable || len(h.store.inserted) != 0 || h.github.opens != 0 {
		t.Fatalf("switched off: %+v", result)
	}
	service, err := NewService(Config{Store: h.store, Toolkits: fixedToolkits{source: tokenSource(t)}, GitHub: h.github,
		Settings: h.settings, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Admit(context.Background(), AdmitRequest{Run: run(), ToolkitID: objectids.ToolkitIDFromTestNumber(7), ToolCallID: "c",
		ConditionType: externalwait.ConditionCIChecksCompleted, Spec: []byte(`{"pr_number":5}`)})
	if err != nil || result.Reason != externalwait.RefusalPollerUnavailable || len(h.store.inserted) != 0 ||
		!strings.Contains(string(result.Result), "run.external_wait.poller_unavailable") {
		t.Fatalf("no poller: %+v %v", result, err)
	}
}

// TestHostOutsideThePollersAllowlistIsRefusedAtAdmission: the run is told
// at once and goes on; nothing is parked.
func TestHostOutsideThePollersAllowlistIsRefusedAtAdmission(t *testing.T) {
	h := newHarness(t)
	h.github.openErr = githubci.ErrEgressRefused
	result := admit(t, h, `{"pr_number":5}`)
	if result.Outcome != OutcomeRefused || result.Reason != externalwait.RefusalEgressNotAllowed ||
		len(h.store.inserted) != 0 || !strings.Contains(string(result.Result), "run.external_wait.egress_not_allowed") {
		t.Fatalf("result = %+v %s", result, result.Result)
	}
}

// TestASweepFailureStillPolls: one bad wait row in the sweep never stops the
// polls of every other wait (code review on #4126).
func TestASweepFailureStillPolls(t *testing.T) {
	h := newHarness(t)
	h.store.sweepErr = errors.New("one bad row")
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "completed", Conclusion: "success"}}
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	if result, err := h.service.Pass(context.Background()); err != nil || result.Decided != 1 || h.kicks.n != 1 {
		t.Fatalf("pass = %+v %v", result, err)
	}
}

// TestASettingsBlipOnlyBacksOff: a transient failure to resolve the
// toolkit's settings backs off; it never ends the waits (code review on
// #4126). A toolkit that is gone ends them not_found.
func TestASettingsBlipOnlyBacksOff(t *testing.T) {
	h := newHarness(t)
	service, err := NewService(Config{Store: h.store, Poller: h.poller, Toolkits: failingToolkits{err: errors.New("vault down")},
		GitHub: h.github, Settings: h.settings, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return h.now }, Draw: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	h.store.targets = []Target{armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	if _, err := service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.decisions) != 0 || len(h.store.records) != 1 || h.store.records[0].TransientStreak != 1 {
		t.Fatalf("decisions %d records %+v", len(h.store.decisions), h.store.records)
	}
	gone, _ := NewService(Config{Store: h.store, Poller: h.poller, Toolkits: failingToolkits{err: ErrToolkitNotFound},
		GitHub: h.github, Settings: h.settings, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return h.now }, Draw: func() float64 { return 0.5 }})
	h.store.targets = []Target{armedTarget(targetWait("w2", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now))}
	_, _ = gone.Pass(context.Background())
	if len(h.store.decisions) != 1 || !strings.Contains(string(h.store.decisions[0].Result), `"reason":"not_found"`) {
		t.Fatalf("decisions = %+v", h.store.decisions)
	}
}

// TestAPassOutOfTimeReleasesItsTargets: a pass near its job timeout gives
// the targets it has not polled back, due at once, instead of holding them.
func TestAPassOutOfTimeReleasesItsTargets(t *testing.T) {
	h := newHarness(t)
	h.store.targets = []Target{
		armedTarget(targetWait("w1", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now)),
		armedTarget(targetWait("w2", externalwait.Spec{Repository: "owner/name", Ref: "main"}, h.now)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.service.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if h.github.opens != 0 || len(h.store.records) != 2 || !h.store.records[0].NextPollAt.Equal(h.now) ||
		h.store.records[0].Polled {
		t.Fatalf("opens %d records %+v", h.github.opens, h.store.records)
	}
}
