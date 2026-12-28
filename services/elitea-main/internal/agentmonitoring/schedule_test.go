package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"
)

type fakeRoster struct{ targets []Target }

func (r fakeRoster) Targets(context.Context) ([]Target, error) { return r.targets, nil }

type fakePlanner struct {
	plan Plan
	err  error
	last *LastRun
}

func (p fakePlanner) Plan(context.Context, objectids.ProjectID, objectids.ApplicationID) (Plan, error) {
	return p.plan, p.err
}
func (p fakePlanner) LastRun(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (*LastRun, error) {
	return p.last, nil
}

type schedulerFixture struct {
	*runnerFixture
	planner   *fakePlanner
	scheduler *Scheduler
	allowed   bool
	checked   int
	// hidden is, per user, the agents a folder hides from them; hiddenCalls
	// counts the questions asked of the folder rule.
	hidden      map[objectids.UserID]map[objectids.ApplicationID]bool
	hiddenCalls int
}

func newSchedulerFixture(t *testing.T, mode string) *schedulerFixture {
	t.Helper()
	f := &schedulerFixture{runnerFixture: newRunnerFixture(t, 12), allowed: true}
	f.planner = &fakePlanner{plan: Plan{VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Dimensions: runRequest(mode, TriggerScheduled).Dimensions}}
	gate, err := NewGate(f.settings, f.consents)
	if err != nil {
		t.Fatal(err)
	}
	f.scheduler, err = NewScheduler(gate, fakeRoster{[]Target{{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: mode, Actor: objectids.UserIDFromTestNumber(7)}}}, f.planner, f.runner,
		func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) {
			f.checked++
			return f.allowed, nil
		},
		func(_ context.Context, _ objectids.ProjectID, user objectids.UserID) (map[objectids.ApplicationID]bool, error) {
			f.hiddenCalls++
			return f.hidden[user], nil
		}, f.store.SetReason, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.scheduler.now = func() time.Time { return testNow }
	return f
}

// Nothing starts while the platform switch is off or the project's consent is
// off: no actor check, no read, no run, no judge call.
func TestNothingStartsWhileTheSwitchOrTheConsentIsOff(t *testing.T) {
	for _, off := range []string{"switch", "consent never given", "consent revoked"} {
		t.Run(off, func(t *testing.T) {
			f := newSchedulerFixture(t, ModeHistory)
			switch off {
			case "switch":
				f.settings.settings.Enabled = false
			case "consent never given":
				f.consents.found = false
			case "consent revoked":
				f.consents.record.State = "revoked"
			}
			if _, err := f.scheduler.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if off == "switch" && f.checked != 0 {
				t.Fatalf("a pass with the switch off reached %d actor checks", f.checked)
			}
			if _, err := f.scheduler.RunNow(t.Context(), Target{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7)}); err != nil {
				t.Fatal(err)
			}
			if f.store.reads != 0 || len(f.judge.prompts) != 0 || len(f.store.ends) != 0 || len(f.auditor.reads) != 0 {
				t.Fatalf("reads %d judge calls %d runs %d", f.store.reads, len(f.judge.prompts), len(f.store.ends))
			}
		})
	}
}

// A pass in a maintenance window starts nothing, and an unreadable switch
// fails the pass.
func TestAPassInMaintenanceStartsNothing(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	f.scheduler.WithPause(func(context.Context) (bool, error) { return true, nil })
	result, err := f.scheduler.Pass(t.Context())
	if err != nil || !result.Paused || f.store.reads != 0 {
		t.Fatalf("result = %+v err = %v reads = %d", result, err, f.store.reads)
	}
	f.scheduler.WithPause(func(context.Context) (bool, error) { return false, errors.New("unreadable") })
	if _, err := f.scheduler.Pass(t.Context()); err == nil || f.store.reads != 0 {
		t.Fatalf("an unreadable switch must fail the pass: err = %v reads = %d", err, f.store.reads)
	}
}

// Due: never run, a changed version, or older than reevaluate_days. A run of
// the same version inside the window is not repeated.
func TestOnlyDueAgentsStart(t *testing.T) {
	cases := []struct {
		name string
		last *LastRun
		due  bool
	}{
		{"never run", nil, true},
		{"same version, fresh", &LastRun{VersionID: objectids.ApplicationVersionIDFromTestNumber(9), StartedAt: testNow.Add(-time.Hour)}, false},
		{"version changed", &LastRun{VersionID: objectids.ApplicationVersionIDFromTestNumber(8), StartedAt: testNow.Add(-time.Hour)}, true},
		{"stale", &LastRun{VersionID: objectids.ApplicationVersionIDFromTestNumber(9), StartedAt: testNow.Add(-25 * time.Hour)}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newSchedulerFixture(t, ModeHistory)
			f.planner.last = c.last
			if _, err := f.scheduler.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if (len(f.store.ends) == 1) != c.due {
				t.Fatalf("runs = %d, want due = %v", len(f.store.ends), c.due)
			}
		})
	}
}

// An actor who lost access starts nothing and the agent says why.
func TestAnActorWhoLostAccessStartsNothing(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	f.allowed = false
	for _, run := range []func() error{
		func() error { _, err := f.scheduler.Pass(t.Context()); return err },
		func() error {
			_, err := f.scheduler.RunNow(t.Context(), Target{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7)})
			return err
		},
	} {
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	if f.store.reads != 0 || len(f.judge.prompts) != 0 || last(f.store.reasons) != ReasonActorLostAccess {
		t.Fatalf("reads %d judge calls %d reason %q", f.store.reads, len(f.judge.prompts), last(f.store.reasons))
	}
}

// The actor was chosen when the roster was read. A folder can deny them the
// agent after that: the run then acts for the next person who saved the watch
// list and may open it, and charges them, not the person who lost the folder.
func TestAFolderThatDeniesTheActorMakesTheRunActForAnotherEligiblePerson(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	f.scheduler.roster = fakeRoster{[]Target{{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7), Fallbacks: []objectids.UserID{objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(9)}}}}
	f.hidden = map[objectids.UserID]map[objectids.ApplicationID]bool{objectids.UserIDFromTestNumber(7): {objectids.ApplicationIDFromTestNumber(3): true}, objectids.UserIDFromTestNumber(8): {objectids.ApplicationIDFromTestNumber(3): true}}
	if _, err := f.scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.store.started) != 1 || f.store.started[0].Actor != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("the run started as %+v, want one run for person 9", f.store.started)
	}
	for _, billing := range f.judge.billing {
		if billing.Actor != objectids.UserIDFromTestNumber(9) {
			t.Fatalf("a judge call was charged to %s, not to the person the run acts for", billing.Actor)
		}
	}
	if len(f.judge.billing) == 0 {
		t.Fatal("the run made no judge call: the test proved nothing")
	}
}

// Nobody who saved the list may open the agent: the run ends before it reads,
// with the registered reason, and says so on the agent's row.
func TestNoEligibleActorEndsTheRunWithTheRegisteredReasonBeforeAnyRead(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	f.scheduler.roster = fakeRoster{[]Target{{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7), Fallbacks: []objectids.UserID{objectids.UserIDFromTestNumber(8)}}}}
	f.hidden = map[objectids.UserID]map[objectids.ApplicationID]bool{objectids.UserIDFromTestNumber(7): {objectids.ApplicationIDFromTestNumber(3): true}, objectids.UserIDFromTestNumber(8): {objectids.ApplicationIDFromTestNumber(3): true}}
	if _, err := f.scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.store.started) != 0 || f.store.reads != 0 || len(f.judge.prompts) != 0 || last(f.store.reasons) != ReasonActorLostAccess {
		t.Fatalf("runs %d reads %d judge calls %d reason %q", len(f.store.started), f.store.reads, len(f.judge.prompts), last(f.store.reasons))
	}
	// Run now: the person who pressed the button cannot open it either.
	f.store.reasons = nil
	if _, err := f.scheduler.RunNow(t.Context(), Target{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7)}); err != nil {
		t.Fatal(err)
	}
	if len(f.store.started) != 0 || last(f.store.reasons) != ReasonActorLostAccess {
		t.Fatalf("run now: runs %d reason %q", len(f.store.started), last(f.store.reasons))
	}
}

// A pass asks the folder rule once per project and person, not once per agent.
func TestAPassAsksTheFolderRuleOncePerProjectAndPerson(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	var targets []Target
	for app := int64(3); app < 3+12; app++ {
		targets = append(targets, Target{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(app)), Mode: ModeHistory, Actor: objectids.UserIDFromTestNumber(7), Fallbacks: []objectids.UserID{objectids.UserIDFromTestNumber(8)}})
	}
	f.scheduler.roster = fakeRoster{targets}
	f.hidden = map[objectids.UserID]map[objectids.ApplicationID]bool{objectids.UserIDFromTestNumber(7): {objectids.ApplicationIDFromTestNumber(5): true}}
	if _, err := f.scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Person 7 for every agent, person 8 for the one agent 7 cannot open.
	if f.hiddenCalls != 2 {
		t.Fatalf("the folder rule was asked %d times for 12 agents, want 2 (one per person)", f.hiddenCalls)
	}
}

// A failing folder rule starts nothing: it is not read as access.
func TestAnUnreadableFolderRuleStartsNothing(t *testing.T) {
	f := newSchedulerFixture(t, ModeHistory)
	f.scheduler.hidden = func(context.Context, objectids.ProjectID, objectids.UserID) (map[objectids.ApplicationID]bool, error) {
		return nil, errors.New("down")
	}
	_, _ = f.scheduler.Pass(t.Context())
	if len(f.store.started) != 0 || f.store.reads != 0 {
		t.Fatalf("runs %d reads %d with an unreadable folder rule", len(f.store.started), f.store.reads)
	}
}

// A Live agent with no Live source is Not Evaluated with no_live_source and
// reads nothing.
func TestALiveAgentWithoutALiveSourceIsNotEvaluated(t *testing.T) {
	f := newSchedulerFixture(t, ModeLive)
	if _, err := f.scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.store.reads != 0 || last(f.store.reasons) != ReasonNoLiveSource {
		t.Fatalf("reads %d reason %q", f.store.reads, last(f.store.reasons))
	}
}

func last(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
