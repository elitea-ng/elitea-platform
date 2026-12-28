package conditionwait

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// actionStore is the person-facing side in memory, on top of memoryStore: who
// may act, the one-a-minute compare-and-set, and what a wait is after a poll
// or a decision.
type actionStore struct {
	*memoryStore
	detail    WaitDetail
	denied    error
	target    Target
	claimable bool
	checked   time.Time
	now       func() time.Time
	requested int
}

func (a *actionStore) ListWaits(context.Context, Selector) ([]WaitDetail, error) {
	return []WaitDetail{a.detail}, a.denied
}

func (a *actionStore) AuthorizeWait(_ context.Context, selector Selector, waitID string, author bool) (WaitDetail, error) {
	if a.denied != nil {
		return WaitDetail{}, a.denied
	}
	if waitID != a.detail.WaitID {
		return WaitDetail{}, ErrWaitNotFound
	}
	detail := a.current()
	detail.CanContinue = author
	return detail, nil
}

func (a *actionStore) RequestCheck(_ context.Context, _ Selector, _ string, interval time.Duration) (time.Duration, error) {
	now := a.now()
	if !a.checked.IsZero() && now.Sub(a.checked) < interval {
		return interval - now.Sub(a.checked), nil
	}
	a.checked = now
	a.requested++
	return 0, nil
}

func (a *actionStore) ClaimTargetForWait(context.Context, string, time.Time, time.Duration) (Target, bool, error) {
	return a.target, a.claimable, nil
}

func (a *actionStore) ReadWait(context.Context, string) (WaitDetail, bool, error) {
	return a.current(), true, nil
}

// current is the wait as the decisions and the cancellations so far left it.
func (a *actionStore) current() WaitDetail {
	detail := a.detail
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, decision := range a.decisions {
		if decision.WaitID == detail.WaitID {
			detail.State = string(externalwait.StateDecided)
			detail.ResumedBy = decision.ResumedBy
			detail.ResumedByUserID = decision.PersonID
		}
	}
	if _, cancelled := a.cancelled[detail.WaitID]; cancelled {
		detail.State = string(externalwait.StateCancelled)
	}
	if len(a.records) > 0 {
		last := a.records[len(a.records)-1]
		if summary, ok := last.Summaries[detail.WaitID]; ok {
			detail.Summary = summary
		}
	}
	return detail
}

type actionHarness struct {
	*harness
	actions *actionStore
}

func newActionHarness(t *testing.T) *actionHarness {
	t.Helper()
	base := &harness{store: &memoryStore{}, github: &fakeGitHub{head: shaA}, kicks: &kicks{},
		now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), settings: &fixedSettings{externalwait.DefaultSettings()},
		suspend: &suspendAll{}, poller: &pollerState{running: true}}
	spec := externalwait.Spec{Repository: "owner/name", PRNumber: 5}
	actions := &actionStore{memoryStore: base.store, now: func() time.Time { return base.now }, claimable: true,
		detail: WaitDetail{WaitID: "w1", ProjectID: objectids.ProjectIDFromTestNumber(3), ApplicationID: objectids.ApplicationIDFromTestNumber(4), ActorUserID: objectids.UserIDFromTestNumber(9), State: string(externalwait.StateWaiting),
			Armed: true, ToolkitID: objectids.ToolkitIDFromTestNumber(7), Spec: spec, CreatedAt: base.now, WaitUntil: base.now.Add(3 * time.Hour),
			Host: "api.github.com", SHA: shaA}}
	actions.target = armedTarget(targetWait("w1", spec, base.now))
	service, err := NewService(Config{Store: base.store, Actions: actions, Poller: base.poller,
		Toolkits: fixedToolkits{source: tokenSource(t)}, GitHub: base.github, Suspensions: base.suspend, Settings: base.settings,
		Resumes: base.kicks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return base.now }, Draw: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	base.service = service
	return &actionHarness{harness: base, actions: actions}
}

var asker = Selector{ProjectID: objectids.ProjectIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(9), ResponseMessageID: "22222222-2222-4222-8222-222222222222"}

func TestCheckNowOnAFinishedCIResumesOnce(t *testing.T) {
	h := newActionHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "completed", Conclusion: "success"}}
	result, err := h.service.CheckNow(context.Background(), asker, "w1")
	if err != nil || !result.Decided || len(h.store.decisions) != 1 || h.kicks.n != 1 {
		t.Fatalf("check now = %+v %v decisions %d kicks %d", result, err, len(h.store.decisions), h.kicks.n)
	}
	if decision := h.store.decisions[0]; decision.ResumedBy != externalwait.ResumedByCondition || !decision.PersonID.IsZero() ||
		decision.Status != externalwait.StatusCompleted {
		t.Fatalf("decision = %+v", decision)
	}
	// The wait is decided: a later click finds nothing open.
	h.now = h.now.Add(2 * time.Minute)
	if _, err := h.service.CheckNow(context.Background(), asker, "w1"); !errors.Is(err, ErrWaitNotOpen) {
		t.Fatalf("second check now on a decided wait = %v", err)
	}
}

func TestCheckNowOnAnUnfinishedCIKeepsWaitingAndSchedulesFromNow(t *testing.T) {
	h := newActionHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		{ID: 2, Name: "go-test", Status: "in_progress"}}
	result, err := h.service.CheckNow(context.Background(), asker, "w1")
	if err != nil || result.Decided || len(h.store.decisions) != 0 || h.kicks.n != 0 {
		t.Fatalf("check now = %+v %v", result, err)
	}
	if result.Progress == nil || result.Progress.Total != 2 || result.Progress.Running != 1 || result.Progress.Passed != 1 {
		t.Fatalf("progress = %+v", result.Progress)
	}
	record := h.store.records[len(h.store.records)-1]
	if !record.NextPollAt.After(h.now) || record.NextPollAt.Sub(h.now) > 10*time.Minute {
		t.Fatalf("next poll %v is not scheduled from now (%v)", record.NextPollAt, h.now)
	}
	// A person's poll is not charged to the poller's share.
	if record.Charged != 0 || !record.Polled {
		t.Fatalf("record = %+v", record)
	}
}

func TestASecondCheckNowInsideTheMinuteIsRefused(t *testing.T) {
	h := newActionHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	if _, err := h.service.CheckNow(context.Background(), asker, "w1"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(20 * time.Second)
	polls := h.github.snapshots
	_, err := h.service.CheckNow(context.Background(), asker, "w1")
	var soon *TooSoonError
	if !errors.As(err, &soon) || soon.RetryAfter != 40*time.Second || h.github.snapshots != polls {
		t.Fatalf("second check now = %v (polls %d -> %d)", err, polls, h.github.snapshots)
	}
	h.now = h.now.Add(time.Minute)
	if _, err := h.service.CheckNow(context.Background(), asker, "w1"); err != nil {
		t.Fatalf("a minute later = %v", err)
	}
}

func TestCheckNowIgnoresTheShareButNotABlock(t *testing.T) {
	h := newActionHarness(t)
	h.github.runs = []externalwait.CheckRun{{ID: 1, Name: "go-test", Status: "in_progress"}}
	// The poller's 10% share is spent: a person's poll still goes.
	h.actions.target.Budget = externalwait.Budget{Limit: 5000, Remaining: 4900, Known: true, WindowStartedAt: h.now,
		PollsUsed: 600, WindowResetAt: h.now.Add(time.Hour)}
	if _, err := h.service.CheckNow(context.Background(), asker, "w1"); err != nil || h.github.snapshots != 1 {
		t.Fatalf("share spent: %v, polls %d", err, h.github.snapshots)
	}
	// A rate limit GitHub announced still holds it: the wait keeps waiting.
	h.now = h.now.Add(2 * time.Minute)
	h.actions.target.Budget = externalwait.Budget{BlockedUntil: h.now.Add(10 * time.Minute)}
	result, err := h.service.CheckNow(context.Background(), asker, "w1")
	if err != nil || result.Decided || h.github.snapshots != 1 {
		t.Fatalf("blocked: %+v %v polls %d", result, err, h.github.snapshots)
	}
	if record := h.store.records[len(h.store.records)-1]; record.Polled || !record.NextPollAt.After(h.now.Add(9*time.Minute)) {
		t.Fatalf("blocked record = %+v", record)
	}
}

func TestCheckNowPolledByAnotherPassStillAnswers(t *testing.T) {
	h := newActionHarness(t)
	h.actions.claimable = false
	result, err := h.service.CheckNow(context.Background(), asker, "w1")
	if err != nil || result.Decided || h.github.opens != 0 {
		t.Fatalf("check now = %+v %v opens %d", result, err, h.github.opens)
	}
}

func TestActionsRefuseWhoMayNotAct(t *testing.T) {
	h := newActionHarness(t)
	h.actions.denied = ErrNotAllowed
	if _, err := h.service.CheckNow(context.Background(), asker, "w1"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("check now = %v", err)
	}
	if _, err := h.service.ContinueNow(context.Background(), asker, "w1"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("continue now = %v", err)
	}
	h.actions.denied = nil
	if _, err := h.service.ContinueNow(context.Background(), asker, "nope"); !errors.Is(err, ErrWaitNotFound) {
		t.Fatalf("unknown wait = %v", err)
	}
	if len(h.store.decisions) != 0 || h.github.opens != 0 {
		t.Fatal("a refused call did something")
	}
}

func TestContinueNowResumesWithPendingChecksMarkedPending(t *testing.T) {
	h := newActionHarness(t)
	h.actions.detail.LastCheckedAt = h.now.Add(-2 * time.Minute)
	h.actions.detail.LastState = &externalwait.Snapshot{SHA: shaA, CheckRuns: []externalwait.CheckRun{
		{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		{ID: 2, Name: "go-test", Status: "in_progress"}, {ID: 3, Name: "rust-test", Status: "queued"},
		{ID: 4, Name: "e2e", Status: "in_progress"}}}
	h.now = h.now.Add(10 * time.Minute)
	result, err := h.service.ContinueNow(context.Background(), asker, "w1")
	if err != nil || result.Replay || len(h.store.decisions) != 1 || h.kicks.n != 1 {
		t.Fatalf("continue now = %+v %v decisions %d kicks %d", result, err, len(h.store.decisions), h.kicks.n)
	}
	decision := h.store.decisions[0]
	if decision.ResumedBy != externalwait.ResumedByPerson || decision.PersonID != objectids.UserIDFromTestNumber(9) ||
		decision.Status != externalwait.StatusResumedEarly || decision.ResumedBy.Counted() {
		t.Fatalf("decision = %+v", decision)
	}
	var body struct {
		Status    string `json:"status"`
		ResumedBy string `json:"resumed_by"`
		Outcome   string `json:"outcome"`
		Counts    struct {
			Success int `json:"success"`
			Pending int `json:"pending"`
		} `json:"counts"`
		Checks []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"checks"`
		WaitedMinutes int `json:"waited_minutes"`
	}
	if err := json.Unmarshal(decision.Result, &body); err != nil || body.Status != "resumed_early" || body.ResumedBy != "person" ||
		body.Outcome != "pending" || body.Counts.Pending != 3 || body.Counts.Success != 1 || body.WaitedMinutes != 10 {
		t.Fatalf("result = %s", decision.Result)
	}
	pending := 0
	for _, check := range body.Checks {
		if check.Conclusion == "pending" {
			pending++
		}
	}
	if pending != 3 {
		t.Fatalf("pending checks in the result = %d: %s", pending, decision.Result)
	}
	// Continue now polls nothing: it resumes at once with what was last seen.
	if h.github.opens != 0 {
		t.Fatalf("continue now opened %d GitHub sessions", h.github.opens)
	}
}

func TestADoubleClickOnContinueNowIsAReplay(t *testing.T) {
	h := newActionHarness(t)
	if _, err := h.service.ContinueNow(context.Background(), asker, "w1"); err != nil {
		t.Fatal(err)
	}
	again, err := h.service.ContinueNow(context.Background(), asker, "w1")
	if err != nil || !again.Replay || len(h.store.decisions) != 1 || h.kicks.n != 1 {
		t.Fatalf("second click = %+v %v decisions %d kicks %d", again, err, len(h.store.decisions), h.kicks.n)
	}
	// Someone else's second click is not a replay of yours: the wait is no
	// longer open for them.
	other := asker
	other.ActorUserID = objectids.UserIDFromTestNumber(10)
	if _, err := h.service.ContinueNow(context.Background(), other, "w1"); !errors.Is(err, ErrWaitNotOpen) {
		t.Fatalf("another person after the decision = %v", err)
	}
}

func TestContinueNowLosingToAPollIsNotOpen(t *testing.T) {
	h := newActionHarness(t)
	// A poll decided the wait between the read and the decision.
	h.store.decisions = append(h.store.decisions, Decision{WaitID: "w1", ResumedBy: externalwait.ResumedByCondition})
	h.actions.detail.State = string(externalwait.StateWaiting)
	detail := h.actions.detail
	h.actions.detail = detail
	if _, err := h.service.ContinueNow(context.Background(), asker, "w1"); !errors.Is(err, ErrWaitNotOpen) {
		t.Fatalf("continue now after a poll decided = %v", err)
	}
	if len(h.store.decisions) != 1 {
		t.Fatalf("decisions = %d", len(h.store.decisions))
	}
}

func TestContinueNowUnderASuspensionEndsTheWaitForGood(t *testing.T) {
	h := newActionHarness(t)
	h.suspend.on = true
	if _, err := h.service.ContinueNow(context.Background(), asker, "w1"); !errors.Is(err, ErrWaitNotOpen) {
		t.Fatalf("continue now under a suspension = %v", err)
	}
	if h.store.cancelled["w1"] != externalwait.EndSuspended || len(h.store.decisions) != 0 || h.kicks.n != 0 {
		t.Fatalf("cancelled %v decisions %d kicks %d", h.store.cancelled, len(h.store.decisions), h.kicks.n)
	}
	if !strings.Contains(externalwait.FaultCode(externalwait.EndSuspended), "run.external_wait") {
		t.Fatal("the suspended end has no registered code")
	}
}
