package rules_test

// The rule overrides against PostgreSQL (ADR-0058 E5.13a, issue 2415): the
// migration creates the table; an override saved through the manager
// changes the evaluator's threshold, window and minimum confidence; a reset
// restores the defaults; a disabled rule writes nothing; a weakening change
// raises platform.control_disabled with its change kind and a strengthening
// one raises none; every change writes one config.changed event; the rule
// #2578 registered is listed and tunable. Runs when ELITEA_TEST_DATABASE_URL
// is set; skips otherwise.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

var ruleAuthor = objectids.UserIDFromTestNumber(42)

// rulesFixture is one replica whose evaluator reads the override cache, the
// manager that saves through it, and the audit observer that raises
// platform.control_disabled.
type rulesFixture struct {
	pool    *pgxpool.Pool
	replica replica
	manager *rules.Manager
}

func newRulesFixture(t *testing.T, set *rules.Set, c *clock) rulesFixture {
	t.Helper()
	pool := newPool(t, 4)
	cache := rules.NewOverrideCache(rules.OverrideCacheConfig{Now: c.Now})
	if err := cache.Prime(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	r := newReplica(t, set, c, cache)
	t.Cleanup(securitysignal.InstallAuditSignals(r.ing))
	m, err := rules.NewManager(pool, r.ev, cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rulesFixture{pool: pool, replica: r, manager: m}
}

func (f rulesFixture) update(t *testing.T, ruleID string, in rules.OverrideInput) rules.RuleState {
	t.Helper()
	st, err := f.manager.Update(context.Background(), ruleID, in, ruleAuthor)
	if err != nil {
		t.Fatalf("update %s: %v", ruleID, err)
	}
	return st
}

// controlDisabledChanges answers the change label of every stored
// platform.control_disabled, in ledger order.
func controlDisabledChanges(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, d := range derivedSignals(t, pool, securitysignal.TypeControlDisabled) {
		for _, l := range d.Canonical.Signal.Labels {
			if change, ok := strings.CutPrefix(l, securitysignal.LabelChange); ok {
				out = append(out, change)
			}
		}
	}
	return out
}

func configChangedEvents(t *testing.T, pool *pgxpool.Pool, action string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event_type = $1 AND event->'data'->>'action' = $2`, string(securityaudit.TypeConfigChanged), action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ptrTo[T any](v T) *T { return &v }

func TestTheMigrationCreatesTheRulesTableAndAnOverrideTunesTheEvaluator(t *testing.T) {
	c := newClock(nine)
	f := newRulesFixture(t, setOf(t, runBurstRule(5)), c)
	var present bool
	if err := f.pool.QueryRow(context.Background(),
		`SELECT to_regclass('elitea_runtime.security_signal_rules') IS NOT NULL`).Scan(&present); err != nil || !present {
		t.Fatalf("the rules table is missing (%v)", err)
	}

	// Threshold 2, window 10 minutes, minimum confidence high.
	st := f.update(t, fixtureRunBurst, rules.OverrideInput{
		Enabled: true, Threshold: ptrTo(2), WindowSeconds: ptrTo(int64(600)),
		MinConfidence: ptrTo(securitysignal.ConfidenceHigh),
	})
	if st.Effective.Threshold != 2 || st.Effective.Window != 10*time.Minute ||
		st.Effective.MinConfidence != securitysignal.ConfidenceHigh || st.Default.Threshold != 5 || st.Override == nil {
		t.Fatalf("state after the update %+v", st)
	}
	if l := f.replica.ev.Rules()[0]; l.Effective != st.Effective {
		t.Fatalf("the evaluator applies %+v, the manager reports %+v", l.Effective, st.Effective)
	}
	// A medium-confidence signal no longer counts.
	ingest(t, f.pool, f.replica, attack("m1", detectorMedium))
	ingest(t, f.pool, f.replica, attack("m2", detectorMedium))
	if n := counterRows(t, f.pool, fixtureRunBurst); n != 0 {
		t.Fatalf("medium signals counted under a high minimum confidence: %d rows", n)
	}
	// Two high-confidence runs fire at the overridden threshold.
	ingest(t, f.pool, f.replica, attack("h1", detectorHigh))
	ingest(t, f.pool, f.replica, attack("h2", detectorHigh))
	if n := len(derivedSignals(t, f.pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("%d derived signals at the overridden threshold, want 1", n)
	}
	// The window: a run seen 11 minutes later counts in a new window only.
	c.Set(nine.Add(11 * time.Minute))
	ingest(t, f.pool, f.replica, attack("h3", detectorHigh))
	if n := len(derivedSignals(t, f.pool, fixtureRunBurst)); n != 1 {
		t.Fatalf("a run outside the 10-minute window fired again (%d)", n)
	}

	// The reset restores the defaults.
	st, err := f.manager.Reset(context.Background(), fixtureRunBurst, ruleAuthor)
	if err != nil {
		t.Fatal(err)
	}
	def := f.replica.ev.Rules()[0].Default
	if st.Override != nil || st.Effective != def || f.replica.ev.Rules()[0].Effective != def {
		t.Fatalf("state after the reset %+v, want the defaults %+v", st, def)
	}
	var rows int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_rules`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("%d override rows after the reset (%v)", rows, err)
	}
	if n := configChangedEvents(t, f.pool, rules.ActionRuleUpdated); n != 1 {
		t.Fatalf("%d config.changed events of the update, want 1", n)
	}
	if n := configChangedEvents(t, f.pool, rules.ActionRuleReset); n != 1 {
		t.Fatalf("%d config.changed events of the reset, want 1", n)
	}

	// Out of bounds and unknown rules are refused; nothing is written.
	if _, err := f.manager.Update(context.Background(), fixtureRunBurst, rules.OverrideInput{Enabled: true, Threshold: ptrTo(0)}, ruleAuthor); !errors.Is(err, rules.ErrOverrideOutOfBounds) {
		t.Fatalf("threshold 0: %v", err)
	}
	if _, err := f.manager.Update(context.Background(), fixtureRunBurst, rules.OverrideInput{Enabled: true, WindowSeconds: ptrTo(int64(30))}, ruleAuthor); !errors.Is(err, rules.ErrOverrideOutOfBounds) {
		t.Fatalf("window 30 s: %v", err)
	}
	if _, err := f.manager.Update(context.Background(), "derived.not_registered", rules.OverrideInput{Enabled: true}, ruleAuthor); !errors.Is(err, rules.ErrUnknownRule) {
		t.Fatalf("unknown rule: %v", err)
	}
	if _, err := f.manager.Update(context.Background(), fixtureRunBurst, rules.OverrideInput{Enabled: true, NotifyRouteID: ptrTo(objectids.V4FromTestNumber[objectids.ObjectID](987654))}, ruleAuthor); !errors.Is(err, rules.ErrNotifyRoute) {
		t.Fatalf("a route that does not exist: %v", err)
	}
	if n := configChangedEvents(t, f.pool, rules.ActionRuleUpdated); n != 1 {
		t.Fatalf("a refused update wrote an audit event (%d)", n)
	}
}

func TestADisabledRuleWritesNothing(t *testing.T) {
	c := newClock(nine)
	f := newRulesFixture(t, setOf(t, runBurstRule(3)), c)
	f.update(t, fixtureRunBurst, rules.OverrideInput{Enabled: false})
	for _, run := range []string{"a", "b", "c", "d", "e", "f"} {
		ingest(t, f.pool, f.replica, attack(run, detectorHigh))
	}
	if n := counterRows(t, f.pool, fixtureRunBurst); n != 0 {
		t.Fatalf("a disabled rule wrote %d counter rows", n)
	}
	if n := len(derivedSignals(t, f.pool, fixtureRunBurst)); n != 0 {
		t.Fatalf("a disabled rule wrote %d derived signals", n)
	}
	var fires int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signal_rule_fires WHERE rule_id = $1`, fixtureRunBurst).Scan(&fires); err != nil || fires != 0 {
		t.Fatalf("a disabled rule wrote %d fires (%v)", fires, err)
	}
	// Still listed.
	all, err := f.manager.List(context.Background())
	if err != nil || len(all) != 1 || all[0].Effective.Enabled {
		t.Fatalf("listing %+v, %v", all, err)
	}
}

func TestAWeakeningRuleChangeRaisesControlDisabled(t *testing.T) {
	c := newClock(nine)
	f := newRulesFixture(t, setOf(t, runBurstRule(5)), c)
	steps := []struct {
		name string
		in   rules.OverrideInput
		want []string
	}{
		{"raise the threshold", rules.OverrideInput{Enabled: true, Threshold: ptrTo(8)}, []string{securitysignal.ChangeRuleThresholdRaised}},
		{"lower the threshold", rules.OverrideInput{Enabled: true, Threshold: ptrTo(3)}, nil},
		{"raise the minimum confidence", rules.OverrideInput{Enabled: true, Threshold: ptrTo(3),
			MinConfidence: ptrTo(securitysignal.ConfidenceHigh)}, []string{securitysignal.ChangeRuleConfidenceRaised}},
		{"shorten the window", rules.OverrideInput{Enabled: true, Threshold: ptrTo(3),
			MinConfidence: ptrTo(securitysignal.ConfidenceHigh), WindowSeconds: ptrTo(int64(600))}, []string{securitysignal.ChangeRuleThresholdRaised}},
		{"widen the window", rules.OverrideInput{Enabled: true, Threshold: ptrTo(3),
			MinConfidence: ptrTo(securitysignal.ConfidenceHigh), WindowSeconds: ptrTo(int64(3600))}, nil},
		{"disable", rules.OverrideInput{Enabled: false, Threshold: ptrTo(3),
			MinConfidence: ptrTo(securitysignal.ConfidenceHigh), WindowSeconds: ptrTo(int64(3600))}, []string{securitysignal.ChangeRuleDisabled}},
		{"enable", rules.OverrideInput{Enabled: true, Threshold: ptrTo(3),
			MinConfidence: ptrTo(securitysignal.ConfidenceHigh), WindowSeconds: ptrTo(int64(3600))}, nil},
	}
	var seen []string
	for _, step := range steps {
		c.Set(c.Now().Add(time.Minute))
		f.update(t, fixtureRunBurst, step.in)
		got := controlDisabledChanges(t, f.pool)
		added := got[len(seen):]
		if (len(added) != 0 || len(step.want) != 0) && !slices.Equal(added, step.want) {
			t.Fatalf("%s raised %v, want %v", step.name, added, step.want)
		}
		seen = got
	}
	if n := configChangedEvents(t, f.pool, rules.ActionRuleUpdated); n != len(steps) {
		t.Fatalf("%d config.changed events for %d changes", n, len(steps))
	}
}

// A rule registered the way #2578 registers derived.admin_membership_spread
// (on the rule set, from its own package's init) is listed, can be tuned,
// and a reset keeps it: no change removes a rule.
func TestTheMembershipSpreadRuleIsListedTunableAndNeverRemoved(t *testing.T) {
	c := newClock(nine)
	f := newRulesFixture(t, setOf(t, rules.MembershipSpread()), c)
	id := securitysignal.TypeAdminMembershipSpread
	st := f.update(t, id, rules.OverrideInput{Enabled: true, Threshold: ptrTo(10)})
	if st.ID != id || st.Effective.Threshold != 10 || st.Default.Threshold != rules.MembershipSpreadThreshold {
		t.Fatalf("state %+v", st)
	}
	if _, err := f.manager.Reset(context.Background(), id, ruleAuthor); err != nil {
		t.Fatal(err)
	}
	all, err := f.manager.List(context.Background())
	if err != nil || len(all) != 1 || all[0].ID != id || all[0].Override != nil {
		t.Fatalf("listing after the reset %+v, %v", all, err)
	}
}
