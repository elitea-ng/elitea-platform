package rules_test

// The rule evaluator (issue #2355, ADR-0058 E1.14a) against a real
// PostgreSQL: a fixture rule and hand-ingested signals. The rule-specific
// tests of derived.repeated_prompt_attack and derived.injection_source are
// #3221's.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

var nine = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func TestTenSignalsOfOneRunAreOneMemberAndTheRuleFiresOnceListingTheRuns(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine.Add(5 * time.Minute))
	r := newReplica(t, setOf(t, runBurstRule(3)), c, nil)
	folded := 0
	for range 10 {
		if out := ingest(t, pool, r, attack("run-a", detectorMedium)); out.Coalesced {
			folded++
		}
	}
	if got := derivedSignals(t, pool, fixtureRunBurst); len(got) != 0 {
		t.Fatalf("ten signals of one run fired the rule: %d", len(got))
	}
	if n := counterRows(t, pool, fixtureRunBurst); n != 1 {
		t.Fatalf("%d counter rows for one run, want 1", n)
	}
	if folded == 0 {
		t.Fatal("no signal was folded by coalescing; the test needs folded signals")
	}
	b, cc := attack("run-b", detectorMedium), attack("run-c", detectorMedium)
	ingest(t, pool, r, b)
	if out := ingest(t, pool, r, cc); !out.Coalesced {
		t.Fatalf("the third run's signal was not folded (%+v): a folded signal must still count", out)
	}
	got := derivedSignals(t, pool, fixtureRunBurst)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 3 || len(sig.Signal.Folded) != 3 {
		t.Fatalf("derived count %d folded %v, want the three runs", sig.Signal.Count, sig.Signal.Folded)
	}
	if !slices.Contains(sig.Signal.Folded, b.EventID) || !slices.Contains(sig.Signal.Folded, cc.EventID) {
		t.Fatalf("the derived signal does not list the contributing signals: %v", sig.Signal.Folded)
	}
	if sig.Actor.Type != "user" || sig.Actor.ID != surrogateOf(t, pool, objectids.UserIDFromTestNumber(11)) || sig.Actor.Role != "subject" {
		t.Fatalf("derived actor %+v, want the subject's surrogate", sig.Actor)
	}
	if got[0].ProjectID != objectids.ProjectIDFromTestNumber(7) || sig.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("derived signal in project %s at %s, want project 7 high", got[0].ProjectID, sig.Signal.Severity)
	}
	// More runs in the same window: one fire per group per window.
	for _, run := range []string{"run-d", "run-e", "run-f", "run-g"} {
		ingest(t, pool, r, attack(run, detectorMedium))
	}
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d derived signals after more runs in the window, want 1", n)
	}
	// The derived signal is never counted by its own rule (nor by any).
	if n := counterRows(t, pool, fixtureRunBurst); n != 7 {
		t.Fatalf("%d counter rows, want the 7 runs only", n)
	}
}

func TestTheTestClockAdvancesWindowsAndAFireConsumesItsMembers(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(3)), c, nil)
	// Two runs at 09:00 and one at 10:30: the first two left the window.
	ingest(t, pool, r, attack("old-1", detectorMedium))
	ingest(t, pool, r, attack("old-2", detectorMedium))
	c.Set(nine.Add(90 * time.Minute))
	ingest(t, pool, r, attack("new-1", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 0 {
		t.Fatalf("members outside the window fired the rule (%d)", n)
	}
	// A burst that straddles an aligned window edge (10:59 and 11:01) is
	// counted whole.
	c.Set(nine.Add(119 * time.Minute))
	ingest(t, pool, r, attack("edge-1", detectorMedium))
	c.Set(nine.Add(121 * time.Minute))
	ingest(t, pool, r, attack("edge-2", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d derived signals for a burst across the window edge, want 1", n)
	}
	// In the next window the consumed members do not fire again: two new
	// runs are not enough, a third is.
	c.Set(nine.Add(181 * time.Minute))
	ingest(t, pool, r, attack("next-1", detectorMedium))
	ingest(t, pool, r, attack("next-2", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("consumed members fired the rule again (%d)", n)
	}
	ingest(t, pool, r, attack("next-3", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 2 {
		t.Fatalf("%d derived signals, want a second fire from three new runs", n)
	}
}

func TestLowConfidenceMovesNoCounterAndMediumDoes(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(3)), c, nil)
	for _, run := range []string{"a", "b", "c"} {
		ingest(t, pool, r, attack(run, detectorLow))
	}
	if n := counterRows(t, pool, fixtureRunBurst); n != 0 {
		t.Fatalf("low confidence moved %d counters", n)
	}
	ingest(t, pool, r, attack("d", detectorMedium))
	ingest(t, pool, r, attack("e", detectorHigh))
	if n := counterRows(t, pool, fixtureRunBurst); n != 2 {
		t.Fatalf("medium and high moved %d counters, want 2", n)
	}
}

func TestASignalWithNoDetectorCountsOnlyFromTheServer(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(3)), c, nil)
	for _, origin := range []string{securitysignal.OriginClient, securitysignal.OriginClientAttested} {
		in := attack("client-"+origin, detectorMedium)
		in.Detector, in.Origin = nil, origin
		ingest(t, pool, r, in)
	}
	if n := counterRows(t, pool, fixtureRunBurst); n != 0 {
		t.Fatalf("a client signal with no detector moved %d counters", n)
	}
	in := attack("server", detectorMedium)
	in.Detector = nil
	ingest(t, pool, r, in)
	if n := counterRows(t, pool, fixtureRunBurst); n != 1 {
		t.Fatalf("a server fact with no detector moved %d counters, want 1", n)
	}
}

func TestAnUnauthenticatedClientSignalAndAnAffectedActorCountNowhere(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(1)), c, nil)
	in := attack("csp", detectorHigh)
	in.Actor = securitysignal.InputActor{Type: "unknown", Role: "subject"}
	in.Origin = securitysignal.OriginClient
	ingest(t, pool, r, in)
	affected := attack("read", detectorHigh)
	affected.Actor.Role = "affected"
	ingest(t, pool, r, affected)
	if n := counterRows(t, pool, fixtureRunBurst); n != 0 {
		t.Fatalf("%d counters moved, want none", n)
	}
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 0 {
		t.Fatalf("%d derived signals, want none", n)
	}
}

func injection(run, document string, claimed *bool, origin string) securitysignal.Input {
	in := attack(run, detectorMedium)
	in.Type, in.Origin = "content.prompt_injection", origin
	in.Actor = securitysignal.InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "affected"}
	in.Provenance = &securitysignal.InputProvenance{Kind: "retrieval", DocumentID: document, Content: []byte("same text"), Claimed: claimed}
	return in
}

func TestClaimedProvenanceFormsNoGroupKey(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, sourceRule(2)), c, nil)
	yes := true
	ingest(t, pool, r, injection("r1", "doc-1", &yes, securitysignal.OriginServer))
	ingest(t, pool, r, injection("r2", "doc-1", nil, securitysignal.OriginClientAttested))
	ingest(t, pool, r, injection("r3", "doc-1", nil, securitysignal.OriginClientAttested))
	if n := counterRows(t, pool, fixtureSource); n != 0 {
		t.Fatalf("claimed provenance moved %d counters", n)
	}
	// Server provenance counts, by source and by digest; the reader (an
	// affected actor) is never the subject of the derived signal.
	ingest(t, pool, r, injection("r4", "doc-1", nil, securitysignal.OriginServer))
	ingest(t, pool, r, injection("r5", "doc-2", nil, securitysignal.OriginServer))
	got := derivedSignals(t, pool, fixtureSource)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want one (by digest: two documents, one text)", len(got))
	}
	sig := got[0].Canonical
	if sig.Actor.Type != "system" || sig.Actor.ID != securitysignal.DerivedActorID {
		t.Fatalf("derived actor %+v names a reader", sig.Actor)
	}
	if sig.Signal.Provenance == nil || sig.Signal.Provenance.Digest == "" || sig.Signal.Provenance.Author != "" {
		t.Fatalf("derived provenance %+v, want the digest and no author", sig.Signal.Provenance)
	}
}

func TestTwoReplicasOverOneDatabaseWriteExactlyOneDerivedSignal(t *testing.T) {
	pool := newPool(t, 16)
	c := newClock(nine.Add(10 * time.Minute))
	set := setOf(t, runBurstRule(5))
	replicas := []replica{newReplica(t, set, c, nil), newReplica(t, set, c, nil)}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for k := range 3 {
				r := replicas[(g+k)%2]
				tx, err := pool.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				if _, err := r.ing.Ingest(ctx, tx, attack(fmt.Sprintf("run-%d-%d", g, k), detectorMedium)); err != nil {
					_ = tx.Rollback(ctx)
					errs <- err
					return
				}
				if err := tx.Commit(ctx); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if n := counterRows(t, pool, fixtureRunBurst); n != 24 {
		t.Fatalf("%d counter rows, want 24 runs", n)
	}
	got := derivedSignals(t, pool, fixtureRunBurst)
	if len(got) != 1 {
		t.Fatalf("%d derived signals across two replicas, want exactly 1", len(got))
	}
	if got[0].Canonical.Signal.Count != 5 {
		t.Fatalf("the derived signal counts %d members, want the threshold (5)", got[0].Canonical.Signal.Count)
	}
}

func TestAnOverrideChangesTheThresholdOutOfBoundsIsIgnoredAndDisabledCountsNothing(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	two, huge := 2, rules.MaxThreshold+1
	short := time.Second
	r := newReplica(t, setOf(t, runBurstRule(5)), c, staticOverrides{fixtureRunBurst: {Threshold: &two, Window: &short}})
	ingest(t, pool, r, attack("a", detectorMedium))
	ingest(t, pool, r, attack("b", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("an override of the threshold to 2 gave %d derived signals", n)
	}
	l := r.ev.Rules()[0]
	if l.Effective.Threshold != 2 || l.Effective.Window != time.Hour || l.Default.Threshold != 5 {
		t.Fatalf("listing %+v: want threshold 2, the out-of-bounds window ignored", l)
	}

	pool2 := newPool(t, 4)
	r2 := newReplica(t, setOf(t, runBurstRule(2)), c, staticOverrides{fixtureRunBurst: {Threshold: &huge}})
	ingest(t, pool2, r2, attack("a", detectorMedium))
	ingest(t, pool2, r2, attack("b", detectorMedium))
	if n := len(derivedSignals(t, pool2, fixtureRunBurst)); n != 1 {
		t.Fatalf("an out-of-bounds threshold was not ignored (%d derived signals)", n)
	}

	pool3 := newPool(t, 4)
	off := false
	r3 := newReplica(t, setOf(t, runBurstRule(1)), c, staticOverrides{fixtureRunBurst: {Enabled: &off}})
	ingest(t, pool3, r3, attack("a", detectorMedium))
	if n := counterRows(t, pool3, fixtureRunBurst); n != 0 {
		t.Fatalf("a disabled rule moved %d counters", n)
	}
	if ls := r3.ev.Rules(); len(ls) != 1 || ls[0].Effective.Enabled || !ls[0].Default.Enabled {
		t.Fatalf("a disabled rule is not listed as registered and off: %+v", ls)
	}
}

func TestTheDerivedSignalIsStoredOnceWhenTheTriggerIsRedelivered(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(2)), c, nil)
	ingest(t, pool, r, attack("a", detectorMedium))
	trigger := attack("b", detectorMedium)
	ingest(t, pool, r, trigger)
	ingest(t, pool, r, trigger)
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d derived signals, want 1", n)
	}
	var fires int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_rule_fires`).Scan(&fires); err != nil {
		t.Fatal(err)
	}
	if fires != 1 {
		t.Fatalf("%d fires, want 1", fires)
	}
}

func TestADerivedSignalListsAtMostTwentyContributingSignals(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(25)), c, nil)
	for k := range 25 {
		c.Set(nine.Add(time.Duration(k) * time.Second))
		ingest(t, pool, r, attack(fmt.Sprintf("run-%02d", k), detectorMedium))
	}
	got := derivedSignals(t, pool, fixtureRunBurst)
	if len(got) != 1 || got[0].Canonical.Signal.Count != 25 || len(got[0].Canonical.Signal.Folded) != 20 {
		t.Fatalf("derived %+v: want count 25 and 20 listed", got)
	}
}

func TestAPersonWithheldPendingErasureIsNeverGrouped(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(2)), c, nil)
	ingest(t, pool, r, attack("a", detectorMedium))
	surrogateOf(t, pool, objectids.UserIDFromTestNumber(11))
	ctx := context.Background()
	// The person is marked between the first and the second signal: the
	// second is withheld by ingest, so it does not count for the subject.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000000011'`); err != nil {
		t.Fatal(err)
	}
	ingest(t, pool, r, attack("b", detectorMedium))
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 0 {
		t.Fatalf("a withheld person was grouped (%d derived signals)", n)
	}
}

func TestPruneDeletesCountersAndFiresPastTheLongestWindow(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(1)), c, nil)
	ingest(t, pool, r, attack("old", detectorMedium))
	c.Set(nine.Add(rules.MaxWindow))
	ingest(t, pool, r, attack("new", detectorMedium))
	counters, fires, err := rules.Prune(context.Background(), pool, nine.Add(rules.MaxWindow+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if counters != 1 || fires != 1 {
		t.Fatalf("pruned %d counters and %d fires, want the old one of each", counters, fires)
	}
	if n := counterRows(t, pool, fixtureRunBurst); n != 1 {
		t.Fatalf("%d counter rows left, want 1", n)
	}
}

func TestMembersAcrossProjectsPutTheDerivedSignalInThePlatformPartition(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(2)), c, nil)
	a, b := attack("a", detectorMedium), attack("b", detectorMedium)
	b.ProjectID = objectids.ProjectIDFromTestNumber(8)
	ingest(t, pool, r, a)
	ingest(t, pool, r, b)
	got := derivedSignals(t, pool, fixtureRunBurst)
	if len(got) != 1 || !got[0].ProjectID.IsZero() {
		t.Fatalf("derived %+v: want one in the platform partition", got)
	}
}

// spreadRule stands in for ADR-0059 R1.11 (#2578), registered from this
// external package the way that story will: two counts per actor
// (distinct projects; distinct projects per target account), one fire per
// actor and window.
func spreadRule() rules.Rule {
	return rules.Rule{
		ID: fixtureSpread, Title: "Fixture: memberships by one actor in many projects",
		GroupBy: rules.GroupByActor,
		Types:   []string{securitysignal.TypeAdminMembershipGranted},
		Groups: func(e securitysignal.Entry) []rules.Group {
			actor, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			out := []rules.Group{{Key: actor}}
			if target, ok := rules.ByTarget(e); ok {
				if both, ok := rules.Compose(actor, target); ok {
					out = append(out, rules.Group{Key: both, Fire: actor})
				}
			}
			return out
		},
		Member: rules.MemberProject, Threshold: 6, Window: 24 * time.Hour,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

// grant is a membership by actor of account in project; ingest names the
// account by its surrogate (#2578).
func grant(actor objectids.UserID, project int64, account objectids.UserID) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: nine, ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)),
		Actor:        securitysignal.InputActor{Type: "user", UserID: actor, Role: "subject"},
		TargetUserID: account,
		Type:         securitysignal.TypeAdminMembershipGranted, Disposition: securitysignal.DispositionObserved,
		AttributeValue: securitysignal.RatingDefault,
	}
}

func TestARuleFromAnotherPackageCountsOnTheSameCountersAndFiresOncePerActor(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, spreadRule()), c, nil)
	// Five grants by actor 21 and five by actor 22: never added together.
	for p := int64(1); p <= 5; p++ {
		ingest(t, pool, r, grant(objectids.UserIDFromTestNumber(21), 100+p, objectids.UserIDFromTestNumber(uint64(500+p))))
		ingest(t, pool, r, grant(objectids.UserIDFromTestNumber(22), 200+p, objectids.UserIDFromTestNumber(uint64(500+p))))
	}
	if n := len(derivedSignals(t, pool, fixtureSpread)); n != 0 {
		t.Fatalf("five grants each by two actors fired %d", n)
	}
	// Actor 21 reaches six projects, then gives one account its sixth
	// project too: both counts reach the threshold, and the actor fires
	// once in the window.
	for p := int64(1); p <= 5; p++ {
		ingest(t, pool, r, grant(objectids.UserIDFromTestNumber(21), 300+p, objectids.UserIDFromTestNumber(600)))
	}
	ingest(t, pool, r, grant(objectids.UserIDFromTestNumber(21), 106, objectids.UserIDFromTestNumber(600)))
	got := derivedSignals(t, pool, fixtureSpread)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want one per actor and window", len(got))
	}
	sig := got[0]
	if !sig.ProjectID.IsZero() || sig.Canonical.Actor.ID != surrogateOf(t, pool, objectids.UserIDFromTestNumber(21)) || sig.Canonical.Signal.Count < 6 {
		t.Fatalf("derived %+v: want the platform partition, actor 21, at least six projects", sig)
	}
}

func TestRunsThatKeepSignallingAfterAFireNeverFireItAgain(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine.Add(59 * time.Minute))
	r := newReplica(t, setOf(t, runBurstRule(3)), c, nil)
	for _, run := range []string{"a", "b", "c"} {
		ingest(t, pool, r, attack(run, detectorMedium))
	}
	// The same three runs signal on, into the next windows, never quiet for
	// a whole window: they were used up by the first fire.
	for k := 1; k <= 3; k++ {
		c.Set(nine.Add(time.Duration(59+k*30) * time.Minute))
		for _, run := range []string{"a", "b", "c"} {
			ingest(t, pool, r, attack(run, detectorMedium))
		}
	}
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d derived signals for the same three runs, want 1", n)
	}
	// After a whole quiet window a run starts a new streak and counts again.
	c.Set(nine.Add(6 * time.Hour))
	for _, run := range []string{"a", "b", "c"} {
		ingest(t, pool, r, attack(run, detectorMedium))
	}
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 2 {
		t.Fatalf("%d derived signals, want a second fire after the runs were quiet for a window", n)
	}
}

func TestABatchCountsAndWritesTheDerivedSignalOnce(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, setOf(t, runBurstRule(3), sourceRule(3)), c, nil)
	ctx := context.Background()
	var inputs []securitysignal.Input
	for _, run := range []string{"a", "b", "c", "d"} {
		inputs = append(inputs, attack(run, detectorMedium))
		in := injection(run, "doc-1", nil, securitysignal.OriginServer)
		in.Actor.Role = "subject"
		inputs = append(inputs, in)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := r.ing.IngestBatch(ctx, tx, inputs)
	if err != nil {
		t.Fatal(err)
	}
	for n, res := range results {
		if res.Err != nil {
			t.Fatalf("input %d: %v", n, res.Err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(derivedSignals(t, pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d subject derived signals from one batch, want 1", n)
	}
	// By source and by digest: two groups of one rule, each fires once.
	if n := len(derivedSignals(t, pool, fixtureSource)); n != 2 {
		t.Fatalf("%d source derived signals from one batch, want 2 (provenance, digest)", n)
	}
}

func TestADerivedSignalThatCannotBeWrittenReleasesItsFireAndKeepsTheRawSignal(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	evRegistry := fixtureRegistry(t)
	ev, err := rules.New(rules.Config{Rules: setOf(t, runBurstRule(2)), Registry: evRegistry, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	// The ingester's registry lacks the derived type, so ingest refuses it.
	ingRegistry := securitysignal.NewRegistry()
	for _, typ := range evRegistry.Types() {
		if typ.Name != fixtureRunBurst {
			if err := ingRegistry.Register(typ); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, d := range evRegistry.Detectors() {
		if err := ingRegistry.RegisterDetector(d.Component, d.Name, d.Confidence); err != nil {
			t.Fatal(err)
		}
	}
	r := replica{ing: securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: signaltest.Keys(), Registry: ingRegistry, Now: c.Now, Counters: ev,
	}), ev: ev}
	a, b := attack("a", detectorMedium), attack("b", detectorMedium)
	b.ProjectID = objectids.ProjectIDFromTestNumber(9) // its own partition: stored as a first row
	ingest(t, pool, r, a)
	ingest(t, pool, r, b)
	var fires, raw int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_rule_fires`).Scan(&fires); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, b.EventID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if fires != 0 || raw != 1 {
		t.Fatalf("fires %d raw %d: want the claim released and the raw signal stored", fires, raw)
	}
}
