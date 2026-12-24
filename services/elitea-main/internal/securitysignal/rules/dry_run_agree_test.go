package rules

// The dry run and the live evaluator agree (ADR-0058 E5.15, issue 2417):
// one fixture, counted once through the path ObserveSignal takes (the
// evaluator's jobs with its settings in effect, observe, count) and once
// through Replay, gives the same fires in the same order. Both run on the
// in-memory store here; dry_run_agree_postgres_integration_test.go holds
// the in-memory store to the Postgres statements it mirrors. No database.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const agreeRule = "derived.test_dry_run_agree"

func agreeEvaluator(t *testing.T, threshold int) (*Evaluator, Rule) {
	t.Helper()
	reg := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := reg.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(securitysignal.Type{
		Name: agreeRule, Title: "Fixture derived type",
		Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
		Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	r := Rule{
		ID: agreeRule, Title: "Fixture: one subject in many runs", GroupBy: GroupByUser,
		Types: []string{"content.jailbreak"},
		Groups: func(e securitysignal.Entry) []Group {
			k, ok := BySubject(e)
			if !ok {
				return nil
			}
			return []Group{{Key: k}}
		},
		Member: MemberRun, Threshold: threshold, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium,
	}
	set := NewSet()
	if err := set.Register(r); err != nil {
		t.Fatal(err)
	}
	ev, err := New(Config{Rules: set, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := ev.Rule(agreeRule)
	return ev, got
}

// agreeFixture is five subjects over three hours: subject n runs n+1
// distinct runs every 20 minutes, each run signalling twice, with a
// low-confidence signal and an affected reader mixed in (neither counts).
func agreeFixture() []ReplayEntry {
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	var out []ReplayEntry
	seq := 0
	add := func(at time.Time, subject, run string, confidence securitysignal.Confidence, role string) {
		seq++
		out = append(out, ReplayEntry{At: at, Entry: securitysignal.Entry{
			EventID: fmt.Sprintf("00000000-0000-4000-8000-%012d", seq), Time: at, ProjectID: objectids.ProjectIDFromTestNumber(7),
			Actor:       securitysignal.Actor{Type: "user", ID: subject, Role: role},
			Correlation: &securitysignal.Correlation{CorrelationID: run},
			Signal: securitysignal.Signal{
				Type: "content.jailbreak", Category: "content", Origin: securitysignal.OriginServer, Confidence: confidence,
			},
		}})
	}
	for slot := range 9 {
		at := start.Add(time.Duration(slot) * 20 * time.Minute)
		for n := range 5 {
			subject := fmt.Sprintf("5e0d3c1a-9f2b-4c7e-a1d8-%012d", n)
			for k := range n + 1 {
				run := fmt.Sprintf("run-%d-%d-%d", n, slot, k)
				add(at.Add(time.Duration(k)*time.Second), subject, run, securitysignal.ConfidenceMedium, "subject")
				add(at.Add(time.Duration(k)*time.Second+time.Millisecond), subject, run, securitysignal.ConfidenceHigh, "subject")
			}
			add(at.Add(30*time.Second), subject, "low-"+subject, securitysignal.ConfidenceLow, "subject")
			add(at.Add(31*time.Second), subject, "read-"+subject, securitysignal.ConfidenceHigh, "affected")
		}
	}
	return out
}

func TestTheDryRunAndTheLiveEvaluatorAgree(t *testing.T) {
	for _, threshold := range []int{2, 3, 6} {
		ev, r := agreeEvaluator(t, threshold)
		entries := agreeFixture()
		ctx := context.Background()

		// The live path: what ObserveSignal does for each entry, on a store
		// that is not a transaction.
		store, cache := newMemCounters(), &baselineCache{}
		var live []Fire
		for _, re := range entries {
			if !ev.countable(re.Entry) {
				continue
			}
			if err := ev.observe(ctx, store, cache, re.Entry, ev.jobs(re.Entry), re.At, func(f firing) error {
				live = append(live, fireOf(f))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		dry, err := ev.Replay(ctx, r, ev.effective(r), entries)
		if err != nil {
			t.Fatal(err)
		}
		if len(live) == 0 {
			t.Fatalf("threshold %d: the fixture fired nothing; the test needs fires", threshold)
		}
		if !reflect.DeepEqual(live, dry) {
			t.Fatalf("threshold %d: live %d fires %+v\ndry run %d fires %+v", threshold, len(live), live, len(dry), dry)
		}
	}
}

func TestADisabledDraftFiresNothing(t *testing.T) {
	ev, r := agreeEvaluator(t, 2)
	s := ev.effective(r)
	s.Enabled = false
	fires, err := ev.Replay(context.Background(), r, s, agreeFixture())
	if err != nil || len(fires) != 0 {
		t.Fatalf("a disabled draft fired %d (%v)", len(fires), err)
	}
}

func TestTheMemoryStoreFollowsTheCounterStatements(t *testing.T) {
	ctx := context.Background()
	m := newMemCounters()
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	rec := func(member string, at time.Time, project int64, server bool) {
		if err := m.record(ctx, memberRow{ruleID: "r", group: "g", member: member, projectID: objectids.ProjectIDFromTestNumber(uint64(project)), at: at,
			eventID: member + at.Format("1504"), window: time.Hour, server: server}); err != nil {
			t.Fatal(err)
		}
	}
	rec("a", t0, 1, true)
	rec("a", t0.Add(10*time.Minute), 2, false) // same streak: server goes false, project follows the newest
	rec("b", t0.Add(20*time.Minute), 1, true)
	_, c, _ := m.countGroup(ctx, groupQuery{ruleID: "r", keyDigest: "g", fireID: "f",
		since: t0.Add(-time.Minute), now: t0.Add(30 * time.Minute), start: t0})
	if c.members != 2 || c.projects != 2 || c.projectID != objectids.ProjectIDFromTestNumber(1) || c.serverMembers != objectids.ProjectIDFromTestNumber(1) || !c.firstSeen.Equal(t0) ||
		!c.lastSeen.Equal(t0.Add(20*time.Minute)) || len(c.contributing) != 2 || c.contributing[0] != "b0920" {
		t.Fatalf("count %+v", c)
	}
	// A fire consumes the members whose streak began before it.
	if ok, _ := m.claimFire(ctx, fireClaim{ruleID: "r", fireID: "f", start: t0, at: t0.Add(30 * time.Minute)}); !ok {
		t.Fatal("the first claim was refused")
	}
	if ok, _ := m.claimFire(ctx, fireClaim{ruleID: "r", fireID: "f", start: t0, at: t0.Add(31 * time.Minute)}); ok {
		t.Fatal("a second claim of one window was accepted")
	}
	fired, _, _ := m.countGroup(ctx, groupQuery{ruleID: "r", keyDigest: "g", fireID: "f",
		since: t0.Add(-time.Minute), now: t0.Add(40 * time.Minute), start: t0})
	if !fired {
		t.Fatal("the window that fired does not say so")
	}
	// After a whole quiet window, member a starts a new streak and counts
	// again in the next window.
	rec("a", t0.Add(2*time.Hour), 1, true)
	_, c, _ = m.countGroup(ctx, groupQuery{ruleID: "r", keyDigest: "g", fireID: "f",
		since: t0.Add(time.Hour + time.Minute), now: t0.Add(2 * time.Hour), start: t0.Add(2 * time.Hour)})
	if c.members != 1 || c.serverMembers != 1 {
		t.Fatalf("after a quiet window: %+v", c)
	}
	if n, _ := m.countHistory(ctx, "r", "g", t0.Add(-time.Minute), t0.Add(time.Hour)); n != 1 {
		t.Fatalf("history rows %d, want b only", n)
	}
}

func TestAReplayStopsWhenItsContextEnds(t *testing.T) {
	ev, r := agreeEvaluator(t, 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fires, err := ev.Replay(ctx, r, ev.effective(r), agreeFixture())
	if !errors.Is(err, context.Canceled) || len(fires) != 0 {
		t.Fatalf("a replay with an ended context: %d fires, %v", len(fires), err)
	}
}

func TestADryRunBeyondTheConcurrencyLimitIsRefused(t *testing.T) {
	ev, r := agreeEvaluator(t, 2)
	// No database: a refused dry run never reaches the scan.
	m := &Manager{evaluator: ev, dryRunSlots: make(chan struct{}, 1)}
	m.dryRunSlots <- struct{}{}
	_, err := m.DryRun(context.Background(), r.ID, DryRunInput{Draft: OverrideInput{Enabled: true}})
	if !errors.Is(err, ErrDryRunBusy) {
		t.Fatalf("a dry run with every slot taken = %v, want ErrDryRunBusy", err)
	}
}
