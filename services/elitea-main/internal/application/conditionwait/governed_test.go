package conditionwait

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// ADR-0045 Amendment 1, A1.6 (#4127): a governed run waits on its toolkit's
// own repository, and every poll is a credential-use decision of the broker.

const governedToken = "poll-token-from-the-broker"

// fakeBroker stands for the credential broker: each Redeem is one recorded
// decision (the real broker writes the decision row and its audit event).
type fakeBroker struct {
	mu        sync.Mutex
	source    GovernedSource
	sourceErr error
	polls     []GovernedPoll
	// answer decides poll number n (1-based); nil permits.
	answer func(n int, poll GovernedPoll) error
	// identity is the target the token is released for; empty is the source's
	// own base. revoke marks the token as an App's.
	identity string
	revoke   bool
}

func (b *fakeBroker) Source(context.Context, string, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (GovernedSource, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.source, b.sourceErr
}

func (b *fakeBroker) Redeem(_ context.Context, poll GovernedPoll) (GovernedToken, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.polls = append(b.polls, poll)
	if b.answer != nil {
		if err := b.answer(len(b.polls), poll); err != nil {
			return GovernedToken{}, err
		}
	}
	identity := b.identity
	if identity == "" {
		identity = "https://api.github.com"
	}
	return GovernedToken{Value: governedToken, ExpiresAt: time.Now().Add(time.Minute), TargetIdentity: identity, Revoke: b.revoke}, nil
}

func (b *fakeBroker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.polls)
}

// neverReadSecret fails the test when Main resolves a toolkit with its secret.
type neverReadSecret struct{ t *testing.T }

func (n neverReadSecret) Toolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (Toolkit, error) {
	n.t.Error("a governed run's toolkit was resolved with its secret")
	return Toolkit{}, errors.New("must not be called")
}

func newGovernedHarness(t *testing.T) (*harness, *fakeBroker) {
	t.Helper()
	h := newHarness(t)
	base, _ := url.Parse("https://api.github.com")
	broker := &fakeBroker{source: GovernedSource{ToolkitType: "github", Repository: "owner/name", Base: base, ProviderType: "github", CredentialReferenceID: "0192f0aa-0000-7000-8000-000000000004"}}
	h.service.governed = broker
	h.service.toolkits = neverReadSecret{t}
	return h, broker
}

func governedRun() RunContext {
	r := run()
	r.Governed = true
	return r
}

func admitGoverned(t *testing.T, h *harness, spec string) AdmitResult {
	t.Helper()
	result, err := h.service.Admit(context.Background(), AdmitRequest{Run: governedRun(), ToolkitID: objectids.ToolkitIDFromTestNumber(7),
		ToolCallID: "call-1", ConditionType: externalwait.ConditionCIChecksCompleted, Spec: []byte(spec)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func governedTarget() Target {
	target := armedTarget(TargetWait{WaitID: "w1", ProjectID: objectids.ProjectIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(9),
		Spec: externalwait.Spec{Repository: "owner/name", PRNumber: 5}, CreatedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		WaitUntil: time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC), ToolkitID: objectids.ToolkitIDFromTestNumber(7), Governed: true,
		ExecutionID: strings.Repeat("a", 32), Generation: 1})
	target.Governed, target.CredentialKey = true, "toolkit:3:7:run:"+strings.Repeat("a", 32)
	return target
}

func pass(t *testing.T, h *harness, target Target) {
	t.Helper()
	h.store.targets = []Target{target}
	if _, err := h.service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func lastResult(h *harness) string {
	if len(h.store.decisions) == 0 {
		return ""
	}
	return string(h.store.decisions[len(h.store.decisions)-1].Result)
}

// Happy path: a governed run waits on its own repository. The admission poll
// and each later poll are decisions, the token reaches only that repository,
// the toolkit's secret is never read, the wait resumes when CI finishes.
func TestAGovernedWaitDecidesEveryPollAndResumesWhenCIFinishes(t *testing.T) {
	h, broker := newGovernedHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	result := admitGoverned(t, h, `{"pr_number":5}`)
	if result.Outcome != OutcomeAdmitted || len(h.store.inserted) != 1 {
		t.Fatalf("admission = %+v", result)
	}
	if key := h.store.inserted[0].Target.CredentialKey; !strings.Contains(key, ":run:"+run().ExecutionID) {
		t.Fatalf("a governed target is its own: %q", key)
	}
	target := governedTarget()
	pass(t, h, target)
	if len(h.store.decisions) != 0 {
		t.Fatalf("resumed while CI runs: %s", lastResult(h))
	}
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "completed", Conclusion: "success"}}
	h.now = h.now.Add(10 * time.Minute)
	pass(t, h, target)
	if !strings.Contains(lastResult(h), `"status":"completed"`) {
		t.Fatalf("result = %s", lastResult(h))
	}
	// One decision at admission and one per poll, none shared.
	if broker.count() != 3 {
		t.Fatalf("decisions = %d, want 3", broker.count())
	}
	ids := map[string]bool{}
	for _, poll := range broker.polls {
		if poll.Repository != "owner/name" || poll.ExecutionID != run().ExecutionID || poll.ProviderType != "github" {
			t.Fatalf("poll = %+v", poll)
		}
		ids[poll.WaitID] = true
	}
	if !ids["call-1"] || !ids["w1"] {
		t.Fatalf("polls name %v", ids)
	}
	if h.github.opens != 0 || len(h.github.tokenOpens) != 3 {
		t.Fatalf("sessions: %d with a secret, %d with a token", h.github.opens, len(h.github.tokenOpens))
	}
	for _, opened := range h.github.tokenOpens {
		if opened.token != governedToken || opened.repository != "owner/name" {
			t.Fatalf("session = %+v", opened)
		}
	}
}

// Revoke in mid-wait: the grant goes away after two polls; the next poll is
// refused, nothing is read from GitHub, and the run resumes with the reason.
func TestRevokingTheGrantMidWaitResumesTheRunWithCredentialUseRefused(t *testing.T) {
	h, broker := newGovernedHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	broker.answer = func(n int, _ GovernedPoll) error {
		if n > 2 {
			return ErrCredentialUseRefused
		}
		return nil
	}
	target := governedTarget()
	pass(t, h, target)
	pass(t, h, target)
	if len(h.store.decisions) != 0 {
		t.Fatalf("resumed too early: %s", lastResult(h))
	}
	snapshots := h.github.snapshots
	pass(t, h, target)
	got := lastResult(h)
	if !strings.Contains(got, `"status":"unavailable"`) || !strings.Contains(got, "credential_use_refused") {
		t.Fatalf("result = %s", got)
	}
	if h.github.snapshots != snapshots || len(h.store.decisions) != 1 {
		t.Fatalf("a refused poll read GitHub (%d reads) or decided %d times", h.github.snapshots-snapshots, len(h.store.decisions))
	}
	if r := h.store.decisions[0]; r.ResumedBy != externalwait.ResumedByCondition || r.Status != externalwait.StatusUnavailable {
		t.Fatalf("decision = %+v", r)
	}
}

// Wrong repository: at admission, and at a later poll when the toolkit's
// saved repository or allowed targets no longer name it. No decision is made
// and no token is asked for another repository.
func TestAGovernedWaitStaysOnTheToolkitsOwnRepository(t *testing.T) {
	t.Run("admission, another repository", func(t *testing.T) {
		h, broker := newGovernedHarness(t)
		result := admitGoverned(t, h, `{"pr_number":1,"repository":"other/repo"}`)
		if result.Reason != externalwait.RefusalRepositoryNotAllowed || broker.count() != 0 || len(h.github.tokenOpens) != 0 {
			t.Fatalf("result = %+v, decisions %d", result, broker.count())
		}
	})
	t.Run("admission, saved repository outside the allowed targets", func(t *testing.T) {
		h, broker := newGovernedHarness(t)
		broker.source.AllowedTargets = []string{"owner/other"}
		result := admitGoverned(t, h, `{"pr_number":1}`)
		if result.Reason != externalwait.RefusalRepositoryNotAllowed || broker.count() != 0 {
			t.Fatalf("result = %+v, decisions %d", result, broker.count())
		}
	})
	t.Run("admission, the owner's pattern allows it", func(t *testing.T) {
		h, broker := newGovernedHarness(t)
		broker.source.AllowedTargets = []string{"owner/*"}
		h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
		if result := admitGoverned(t, h, `{"pr_number":1}`); result.Outcome != OutcomeAdmitted {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("a later poll after the targets changed", func(t *testing.T) {
		h, broker := newGovernedHarness(t)
		h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "x", Status: "queued"}}
		broker.source.AllowedTargets = []string{"owner/other"}
		pass(t, h, governedTarget())
		if got := lastResult(h); !strings.Contains(got, `"status":"unavailable"`) || !strings.Contains(got, "repository_not_allowed") {
			t.Fatalf("result = %s", got)
		}
		if broker.count() != 0 || len(h.github.tokenOpens) != 0 {
			t.Fatalf("a decision or a token for a repository the toolkit no longer allows")
		}
	})
}

// Broker unavailable: not a refusal. The poll is tried again within the
// wait's limits; the wait is not decided; a recovered broker goes on.
func TestABrokerThatIsDownForAMomentIsRetriedAndNotARefusal(t *testing.T) {
	h, broker := newGovernedHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	broker.answer = func(n int, _ GovernedPoll) error {
		if n <= 2 {
			return ErrCredentialUseUnavailable
		}
		return nil
	}
	target := governedTarget()
	for range 2 {
		pass(t, h, target)
	}
	if len(h.store.decisions) != 0 || len(h.github.tokenOpens) != 0 {
		t.Fatalf("an unavailable broker decided the wait: %s", lastResult(h))
	}
	last := h.store.records[len(h.store.records)-1]
	if last.TransientStreak < 1 {
		t.Fatalf("transient streak = %d, want at least 1", last.TransientStreak)
	}
	if !last.NextPollAt.After(h.now) || last.NextPollAt.After(h.now.Add(15*time.Minute+time.Minute)) {
		t.Fatalf("next poll %v is not a bounded retry from %v", last.NextPollAt, h.now)
	}
	// The broker is back: the poll goes through and CI finishing resumes.
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "completed", Conclusion: "success"}}
	pass(t, h, target)
	if !strings.Contains(lastResult(h), `"status":"completed"`) {
		t.Fatalf("result = %s", lastResult(h))
	}
}

func TestAnUnavailableBrokerAtAdmissionAnswersUnavailableAndAnswersNoRefusal(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.answer = func(int, GovernedPoll) error { return ErrCredentialUseUnavailable }
	result := admitGoverned(t, h, `{"pr_number":5}`)
	if result.Outcome != OutcomeFinished || !strings.Contains(string(result.Result), externalwait.ReasonGitHubUnavailable) ||
		strings.Contains(string(result.Result), "credential_use_refused") || len(h.store.inserted) != 0 {
		t.Fatalf("result = %+v %s", result, result.Result)
	}
}

func TestARefusedAdmissionPollRefusesTheWaitAndWithoutABrokerItIsRefused(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.answer = func(int, GovernedPoll) error { return ErrCredentialUseRefused }
	if result := admitGoverned(t, h, `{"pr_number":5}`); result.Reason != externalwait.ReasonCredentialUseRefused ||
		len(h.store.inserted) != 0 {
		t.Fatalf("result = %+v", result)
	}
	h.service.governed = nil
	if result := admitGoverned(t, h, `{"pr_number":5}`); result.Reason != externalwait.ReasonCredentialUseRefused {
		t.Fatalf("no broker: %+v", result)
	}
}

// Main restart in mid-wait: nothing is held in memory. A new service over the
// same durable rows (the wait's parked run, the target's schedule) makes the
// next poll's decision for the same run and resumes it.
func TestAGovernedWaitSurvivesARestartOfMain(t *testing.T) {
	h, broker := newGovernedHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	target := governedTarget()
	pass(t, h, target)
	record := h.store.records[len(h.store.records)-1]
	// The process restarts: a new service, a new broker client, the target as
	// the store hands it back from its rows.
	h2 := newHarness(t)
	h2.store, h2.github = h.store, h.github
	broker2 := &fakeBroker{source: broker.source}
	service, err := NewService(Config{Store: h.store, Poller: h2.poller, Toolkits: neverReadSecret{t}, GitHub: h.github,
		Governed: broker2, Suspensions: h2.suspend, Settings: h2.settings, Resumes: h2.kicks,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return h.now.Add(20 * time.Minute) },
		Draw: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	resumed := governedTarget()
	resumed.ETags, resumed.LastState, resumed.PollCount = record.ETags, record.LastState, 1
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "completed", Conclusion: "success"}}
	h.store.targets = []Target{resumed}
	if _, err := service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastResult(h), `"status":"completed"`) || broker2.count() != 1 {
		t.Fatalf("result = %s, decisions after the restart %d", lastResult(h), broker2.count())
	}
	if p := broker2.polls[0]; p.ExecutionID != run().ExecutionID || p.Generation != 1 || p.WaitID != "w1" {
		t.Fatalf("the restarted poll is for %+v", p)
	}
}

// Volume: a governed target is never shared, so each parked run polls on its
// own; the number of decisions is bounded by the wait's limits.
func TestAGovernedWaitsDecisionsAreBoundedByItsLimits(t *testing.T) {
	count := func(limit time.Duration) int {
		polls, at := 0, time.Duration(0)
		for at < limit {
			polls++
			at += externalwait.NextInterval(polls - 1)
		}
		return polls
	}
	if got := count(3 * time.Hour); got > 40 {
		t.Fatalf("3 hours (the default) = %d polls", got)
	}
	if got := count(6 * time.Hour); got > 75 {
		t.Fatalf("6 hours (the maximum of a wait) = %d polls", got)
	}
	if got := count(48 * time.Hour); got > 580 {
		t.Fatalf("48 hours (the bound of the setting) = %d polls", got)
	}
}

// The decision's resource is the toolkit's saved spelling at admission and at
// every poll, whatever the agent typed and whatever the wait stored in lower
// case, because the grant's resource check is exact.
func TestTheDecisionUsesTheToolkitsSavedSpellingAtEveryPoll(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.source.Repository = "Owner/Name"
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	if result := admitGoverned(t, h, `{"pr_number":5,"repository":"OWNER/name"}`); result.Outcome != OutcomeAdmitted {
		t.Fatalf("admission = %+v", result)
	}
	target := governedTarget()
	target.Repository = "owner/name"
	pass(t, h, target)
	if broker.count() != 2 {
		t.Fatalf("decisions = %d", broker.count())
	}
	for _, poll := range broker.polls {
		if poll.Repository != "Owner/Name" {
			t.Fatalf("the decision's resource is %q, want the saved spelling", poll.Repository)
		}
	}
	for _, opened := range h.github.tokenOpens {
		if opened.repository != "Owner/Name" {
			t.Fatalf("session repository %q", opened.repository)
		}
	}
}

// A token goes only to the host the broker released it for.
func TestATokenReleasedForAnotherHostIsRefusedAndRevoked(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.identity, broker.revoke = "https://ghe.example.com", true
	result := admitGoverned(t, h, `{"pr_number":5}`)
	if result.Outcome != OutcomeRefused || result.Reason != externalwait.ReasonCredentialUseRefused {
		t.Fatalf("admission = %+v", result)
	}
	if len(h.github.tokenOpens) != 0 || len(h.github.revoked) != 1 || h.github.revoked[0] != governedToken {
		t.Fatalf("opens %d, revoked %v", len(h.github.tokenOpens), h.github.revoked)
	}
	// A path or case difference is the same base; another path is not.
	base, _ := url.Parse("https://API.github.com/")
	if !sameBase("https://api.github.com", base) || sameBase("https://api.github.com/api/v3", base) {
		t.Fatal("base comparison")
	}
}

// An App token minted for a poll that never became a session is revoked.
func TestAnAppTokenIsRevokedWhenNoSessionOpens(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.revoke = true
	h.github.openErr = githubci.ErrInvalid
	admitGoverned(t, h, `{"pr_number":5}`)
	if len(h.github.revoked) != 1 {
		t.Fatalf("revoked %v", h.github.revoked)
	}
	// A personal token has nothing to revoke.
	h, broker = newGovernedHarness(t)
	h.github.openErr = githubci.ErrInvalid
	admitGoverned(t, h, `{"pr_number":5}`)
	if len(h.github.revoked) != 0 {
		t.Fatalf("revoked %v", h.github.revoked)
	}
	_ = broker
}

// Two governed runs with one credential reference share one hourly budget and
// stay two targets.
func TestTwoGovernedRunsWithOneCredentialShareOneBudget(t *testing.T) {
	h, _ := newGovernedHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	admitGoverned(t, h, `{"pr_number":5}`)
	second := governedRun()
	second.ExecutionID = strings.Repeat("b", 32)
	second.ResponseMessageID = "00000000-0000-7000-8000-0000000000bb"
	if _, err := h.service.Admit(context.Background(), AdmitRequest{Run: second, ToolkitID: objectids.ToolkitIDFromTestNumber(7),
		ToolCallID: "call-2", ConditionType: externalwait.ConditionCIChecksCompleted, Spec: []byte(`{"pr_number":5}`)}); err != nil {
		t.Fatal(err)
	}
	if len(h.store.inserted) != 2 {
		t.Fatalf("inserted %d", len(h.store.inserted))
	}
	first, other := h.store.inserted[0].Target.CredentialKey, h.store.inserted[1].Target.CredentialKey
	if first == other {
		t.Fatalf("a governed target is the run's own: %q", first)
	}
	if externalwait.BudgetKey(first) != externalwait.BudgetKey(other) || !strings.Contains(externalwait.BudgetKey(first), "0192f0aa-0000-7000-8000-000000000004") ||
		strings.Contains(externalwait.BudgetKey(first), ":run:") {
		t.Fatalf("budget keys %q and %q", externalwait.BudgetKey(first), externalwait.BudgetKey(other))
	}
}

// A run that repeats the call does not make a decision each time: the cheap
// limits come before the broker.
func TestTheCheapLimitsComeBeforeTheBrokersDecision(t *testing.T) {
	h, broker := newGovernedHarness(t)
	h.store.refuse = externalwait.RefusalOneWaitPerResponse
	for range 3 {
		result := admitGoverned(t, h, `{"pr_number":5}`)
		if result.Outcome != OutcomeRefused || result.Reason != externalwait.RefusalOneWaitPerResponse {
			t.Fatalf("admission = %+v", result)
		}
	}
	if broker.count() != 0 || len(h.github.tokenOpens) != 0 {
		t.Fatalf("decisions %d, sessions %d", broker.count(), len(h.github.tokenOpens))
	}
}

// A run or stored context that is gone is a definite end, not a broker that
// may come back.
func TestAGoneRunIsADefiniteEndAtAdmissionAndAtAPoll(t *testing.T) {
	h, broker := newGovernedHarness(t)
	broker.answer = func(int, GovernedPoll) error { return ErrToolkitNotFound }
	if result := admitGoverned(t, h, `{"pr_number":5}`); result.Outcome != OutcomeRefused || result.Reason != externalwait.RefusalToolkitUnsupported {
		t.Fatalf("admission = %+v", result)
	}
	pass(t, h, governedTarget())
	if got := lastResult(h); !strings.Contains(got, externalwait.ReasonNotFound) {
		t.Fatalf("result = %s", got)
	}
}
