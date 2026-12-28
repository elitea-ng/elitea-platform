package rules_test

// derived.authn_spray (ADR-0058 decision 5, E2.8 #2367) against
// PostgreSQL with the test clock: the floor, the baseline and its multiple.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

/* ── derived.authn_spray ─────────────────────────────────────────────────── */

// The first week has no baseline: the threshold is the floor of 20
// distinct accounts in 10 minutes.
func TestInTheFirstWeekTheSprayFiresAtTheFloor(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 25)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for k := 1; k <= 19; k++ {
		c.Set(identityStart.Add(time.Duration(k) * 20 * time.Second))
		ingest(t, pool, r, failedSignIn(c, k, fmt.Sprintf("198.51.%d.1", k)))
		// A repeat of an account is not a new account.
		ingest(t, pool, r, failedSignIn(c, k, fmt.Sprintf("198.51.%d.2", k)))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 0 {
		t.Fatalf("19 accounts fired %d sprays", len(got))
	}
	c.Set(identityStart.Add(9 * time.Minute))
	ingest(t, pool, r, failedSignIn(c, 20, "198.51.20.1"))
	got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray)
	if len(got) != 1 {
		t.Fatalf("%d sprays at 20 accounts, want 1", len(got))
	}
	if !got[0].ProjectID.IsZero() || !hasLabel(got[0], "group:deployment") || got[0].Canonical.Target != nil {
		t.Fatalf("spray %+v", got[0])
	}
}

// With a 7-day baseline of about 11 distinct accounts per window (the
// windows of the last 7 days hold 11 each; the oldest is cut by the sliding
// period, so the mean is just under 11), the threshold is the smallest count
// above 3 x baseline: 32 accounts give none, 33 give one.
func TestTheSprayThresholdRisesAboveTheBaseline(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 40)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	// The first failure records the history group; copy it into every
	// window of the last 7 days, 11 accounts each.
	c.Set(identityStart.Add(-10 * time.Minute))
	ingest(t, pool, r, failedSignIn(c, 40, "203.0.113.40"))
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_counters (rule_id, group_key, member_id, project_id, first_seen, last_seen, event_id)
SELECT h.rule_id, h.group_key, 'hist:' || w || ':' || m, '00000000-0000-0000-0000-000000000000'::uuid, t, t, h.event_id
  FROM (SELECT rule_id, group_key, event_id FROM elitea_runtime.security_signal_counters
         WHERE rule_id = $1 AND member_id LIKE '%@%' LIMIT 1) AS h,
       generate_series(1, 1008) AS w, generate_series(1, 11) AS m,
       LATERAL (SELECT $2::timestamptz - w * interval '10 minutes' + interval '1 second' AS t) AS at
 WHERE w > 1`, securitysignal.TypeAuthnSpray, identityStart); err != nil {
		t.Fatal(err)
	}
	r = identityReplica(t, c, nil) // a fresh baseline cache
	for k := 1; k <= 32; k++ {
		c.Set(identityStart.Add(time.Duration(k) * 15 * time.Second))
		ingest(t, pool, r, failedSignIn(c, k, "203.0.113.1"))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 0 {
		t.Fatalf("32 accounts over a baseline of about 11 fired %d", len(got))
	}
	ingest(t, pool, r, failedSignIn(c, 33, "203.0.113.1"))
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 1 {
		t.Fatalf("33 accounts gave %d sprays, want 1", len(got))
	}
}

func TestTheSprayMultipleIsTunable(t *testing.T) {
	multiple := 1.0
	floor := 5
	pool := newPool(t, 4)
	seedAccounts(t, pool, 6)
	c := newClock(identityStart)
	r := identityReplica(t, c, staticOverrides{securitysignal.TypeAuthnSpray: {Threshold: &floor, Multiple: &multiple}})
	for _, l := range r.ev.Rules() {
		if l.ID == securitysignal.TypeAuthnSpray && (l.Effective.Multiple != 1 || l.Default.Multiple != rules.AuthnSprayMultiple) {
			t.Fatalf("listing %+v", l)
		}
	}
	for k := 1; k <= 5; k++ {
		ingest(t, pool, r, failedSignIn(c, k, "203.0.113.1"))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 1 {
		t.Fatalf("a floor of 5 gave %d sprays", len(got))
	}
}

// One failed sign-in for each of 30 accounts, from 30 distinct /64s of 30
// distinct /48s, in 10 minutes: a spray, and no burst (no account and no
// client repeats).
func TestThirtyAccountsFromThirtyNetworksFireTheSprayAndNoBurst(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 30)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for k := 1; k <= 30; k++ {
		c.Set(identityStart.Add(time.Duration(k) * 15 * time.Second))
		ingest(t, pool, r, failedSignIn(c, k, fmt.Sprintf("2001:db8:%x:1::/64", k)))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 1 {
		t.Fatalf("%d sprays, want 1", len(got))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("%d bursts, want none", len(got))
	}
}
