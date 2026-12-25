package rules_test

// The dry run against PostgreSQL (ADR-0058 E5.15, issue 2417): signals
// ingested through a live replica fire the rule; a dry run of the same
// settings over the stored signals finds the same fires with the same
// contributing signals (the in-memory counters agree with the Postgres
// statements), a stricter draft finds none, a dry run writes nothing (no
// counter, fire, signal or rule row), and a row bound cuts the scan short
// and says so. Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// uncoalesced is a fixture raw type that never coalesces: every signal of
// it is a ledger row, so the stored history is every signal the live
// evaluator counted (a coalesced type is covered by
// api/v2/security/dry_run_postgres_integration_test.go).
const uncoalesced = "content.test_uncoalesced"

// uncoalescedFixture is one replica whose evaluator counts runBurstRule over
// the uncoalesced type, the manager over it, and the audit observer.
func uncoalescedFixture(t *testing.T, c *clock) rulesFixture {
	t.Helper()
	pool := newPool(t, 4)
	reg := fixtureRegistry(t)
	if err := reg.Register(securitysignal.Type{
		Name: uncoalesced, Title: "Fixture raw type that never coalesces",
		Dispositions: []securitysignal.Disposition{securitysignal.DispositionBlocked},
		Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionBlocked, Severity: securitysignal.SeverityHigh}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	rule := runBurstRule(3)
	rule.Types = []string{uncoalesced}
	ev, err := rules.New(rules.Config{Rules: setOf(t, rule), Registry: reg, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Registry: reg, Now: c.Now, Counters: ev})
	t.Cleanup(securitysignal.InstallAuditSignals(ing))
	m, err := rules.NewManager(pool, ev, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rulesFixture{pool: pool, replica: replica{ing: ing, ev: ev}, manager: m}
}

// runOf is an uncoalesced signal of user in one run.
func runOf(user objectids.UserID, run string) securitysignal.Input {
	in := attack(run, detectorMedium)
	in.EventID = uuid.NewString()
	in.Type = uncoalesced
	in.Actor.UserID = user
	return in
}

type tableCounts struct{ counters, fires, signals, rules int }

func countTables(t *testing.T, pool *pgxpool.Pool) tableCounts {
	t.Helper()
	var c tableCounts
	if err := pool.QueryRow(context.Background(), `
SELECT (SELECT count(*) FROM elitea_runtime.security_signal_counters),
       (SELECT count(*) FROM elitea_runtime.security_signal_rule_fires),
       (SELECT count(*) FROM elitea_runtime.security_signals),
       (SELECT count(*) FROM elitea_runtime.security_signal_rules)`).Scan(&c.counters, &c.fires, &c.signals, &c.rules); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestADryRunFindsTheLiveFiresAndWritesNothing(t *testing.T) {
	c := newClock(nine)
	f := uncoalescedFixture(t, c)
	ctx := context.Background()
	for number := uint64(11); number <= 14; number++ {
		user := objectids.UserIDFromTestNumber(number)
		for _, run := range []string{"a", "b", "c"} {
			ingest(t, f.pool, f.replica, runOf(user, run))
		}
	}
	// A fifth person in two runs only: no fire.
	ingest(t, f.pool, f.replica, runOf(objectids.UserIDFromTestNumber(15), "a"))
	ingest(t, f.pool, f.replica, runOf(objectids.UserIDFromTestNumber(15), "b"))
	live := derivedSignals(t, f.pool, fixtureRunBurst)
	if len(live) != 4 {
		t.Fatalf("%d live fires, want 4", len(live))
	}

	before := countTables(t, f.pool)
	in := rules.DryRunInput{Draft: rules.OverrideInput{Enabled: true}, Since: nine.Add(-time.Hour), Until: nine.Add(time.Hour)}
	res, err := f.manager.DryRun(ctx, fixtureRunBurst, in)
	if err != nil {
		t.Fatal(err)
	}
	if after := countTables(t, f.pool); after != before {
		t.Fatalf("a dry run wrote: before %+v after %+v", before, after)
	}
	if res.Fires != 4 || len(res.Matches) != 4 || res.Truncated || res.Scanned != 14 || res.Coalesced != 0 {
		t.Fatalf("dry run %+v, want the 4 live fires over 14 signals", res)
	}
	// Each dry-run fire has the contributing signals of one live fire.
	var liveSets, drySets [][]string
	for _, d := range live {
		liveSets = append(liveSets, slices.Sorted(slices.Values(d.Canonical.Signal.Folded)))
	}
	for _, m := range res.Matches {
		drySets = append(drySets, slices.Sorted(slices.Values(m.Contributing)))
		if m.GroupKinds != "subject" || m.Subject == "" || len(m.Key) != 16 || m.Members != 3 {
			t.Fatalf("match %+v", m)
		}
	}
	key := func(s []string) string { return slices.Min(s) }
	slices.SortFunc(liveSets, func(a, b []string) int { return compareStrings(key(a), key(b)) })
	slices.SortFunc(drySets, func(a, b []string) int { return compareStrings(key(a), key(b)) })
	for i := range liveSets {
		if !slices.Equal(liveSets[i], drySets[i]) {
			t.Fatalf("fire %d: live %v, dry run %v", i, liveSets[i], drySets[i])
		}
	}

	// A stricter draft (four runs) would not have fired.
	res, err = f.manager.DryRun(ctx, fixtureRunBurst, rules.DryRunInput{
		Draft: rules.OverrideInput{Enabled: true, Threshold: ptrTo(4)}, Since: in.Since, Until: in.Until,
	})
	if err != nil || res.Fires != 0 || len(res.Matches) != 0 {
		t.Fatalf("a draft of four runs: %+v (%v), want no fire", res, err)
	}
	// No platform.control_disabled: nothing was saved.
	if got := controlDisabledChanges(t, f.pool); len(got) != 0 {
		t.Fatalf("a dry run raised %v", got)
	}

	// The row bound cuts the scan short and says so.
	f.manager.SetDryRunBounds(rules.DryRunBounds{MaxRows: 5})
	res, err = f.manager.DryRun(ctx, fixtureRunBurst, in)
	if err != nil || !res.Truncated || res.TruncatedBy != rules.TruncatedByRows || res.Scanned != 5 || res.MaxRows != 5 {
		t.Fatalf("a bounded dry run: %+v (%v)", res, err)
	}
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
