package rules_test

// The identity and access rules of ADR-0058 decision 5 (E2.8, #2367) as
// registered on Default, against PostgreSQL with the test clock: real
// ingest (the failed sign-in resolved to its account as the target), real
// counters, the pre-authentication aggregation of the buffer. No test
// sleeps on the rule clock.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// identityStart is the start of an aligned 10-minute window.
var identityStart = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

// identityReplica is one replica over Default with the client keys trusted.
func identityReplica(t *testing.T, c *clock, overrides rules.Overrides) replica {
	t.Helper()
	r := newReplica(t, rules.Default(), c, overrides)
	r.ev.SetClientKeysTrusted(true)
	routes := chi.NewRouter()
	for n := range 30 {
		routes.Get(fmt.Sprintf("/api/v2/probe%d/{project_id}", n), func(http.ResponseWriter, *http.Request) {})
	}
	table, err := securitysignal.NewRouteTable(routes)
	if err != nil {
		t.Fatal(err)
	}
	r.ing.SetRoutes(table)
	return r
}

// seedAccounts writes n accounts (ids 500+k, emails person<k>@example.com).
func seedAccounts(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user (id, email)
SELECT 500 + k, 'person' || k || '@example.com' FROM generate_series(1, $1) AS k`, n); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
}

// failedSignIn is a failed sign-in naming account k from clientKey.
func failedSignIn(c *clock, k int, clientKey string) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: c.Now(), Type: securitysignal.TypeAuthnFailed,
		Disposition:       securitysignal.DispositionRejected,
		Actor:             securitysignal.InputActor{Type: "unknown", Role: "subject"},
		Labels:            []string{securitysignal.LabelReason + "password_invalid", securitysignal.LabelPlane + "password"},
		AccountIdentifier: fmt.Sprintf("person%d@example.com", k), AccountIsTarget: true,
		ClientKey: clientKey,
	}
}

func throttled(c *clock, clientKey string) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: c.Now(), Type: securitysignal.TypeAuthnThrottled,
		Disposition: securitysignal.DispositionThrottled,
		Actor:       securitysignal.InputActor{Type: "unknown", Role: "subject"},
		Labels:      []string{securitysignal.LabelStage + "password"}, ClientKey: clientKey,
	}
}

func hasLabel(d derived, label string) bool { return slices.Contains(d.Canonical.Signal.Labels, label) }

/* ── derived.authn_burst ─────────────────────────────────────────────────── */

func TestTenFailedSignInsForOneAccountInFiveMinutesGiveOneBurstAndNineGiveNone(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 2)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for n := range 9 {
		c.Set(identityStart.Add(time.Duration(n) * 30 * time.Second))
		// Nine addresses: the account, not the client, is the group.
		ingest(t, pool, r, failedSignIn(c, 1, fmt.Sprintf("198.51.100.%d", n+1)))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("nine failures fired %d", len(got))
	}
	// Another account's failures never add up with the first.
	ingest(t, pool, r, failedSignIn(c, 2, "198.51.100.50"))
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("a second account fired %d", len(got))
	}
	c.Set(identityStart.Add(4*time.Minute + 50*time.Second))
	ingest(t, pool, r, failedSignIn(c, 1, "198.51.100.60"))
	got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst)
	if len(got) != 1 {
		t.Fatalf("%d bursts after ten failures, want 1", len(got))
	}
	d := got[0]
	if d.Canonical.Target == nil || d.Canonical.Target.ID != surrogateOf(t, pool, 501) || d.Canonical.Target.Type != "user" {
		t.Fatalf("target %+v, want the account by its surrogate", d.Canonical.Target)
	}
	if !hasLabel(d, "half:"+rules.HalfAccount) || d.Canonical.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("labels %v severity %s", d.Canonical.Signal.Labels, d.Canonical.Signal.Severity)
	}
	if d.Canonical.Actor.Type == "user" {
		t.Fatalf("the burst names the account as the actor: %+v", d.Canonical.Actor)
	}
	// More failures in the same window add no second burst.
	for range 5 {
		ingest(t, pool, r, failedSignIn(c, 1, "198.51.100.61"))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthnBurst)); n != 1 {
		t.Fatalf("%d bursts in one window", n)
	}
}

func TestTenFailuresSpreadOverMoreThanFiveMinutesGiveNoBurst(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 1)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for n := range 10 {
		c.Set(identityStart.Add(time.Duration(n) * 40 * time.Second)) // 6 minutes
		ingest(t, pool, r, failedSignIn(c, 1, "198.51.100.1"))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("failures over six minutes fired %d", len(got))
	}
}

// A flood from one client inside one second reaches the evaluator as one
// pre-authentication aggregation entry; the rule counts every signal it
// stands for.
func TestAnAggregatedFloodCountsEverySignalItStandsFor(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 1)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: r.ing, DB: pool, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go buffer.Run(ctx)
	for range 12 {
		if !buffer.Offer(securitysignal.BudgetPreAuth, failedSignIn(c, 1, "198.51.100.7")) {
			t.Fatal("offer refused")
		}
	}
	if err := buffer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = $1`,
		securitysignal.TypeAuthnFailed).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("%d stored rows, want the one aggregation entry", rows)
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 1 {
		t.Fatalf("%d bursts from an aggregated flood of 12, want 1", len(got))
	}
}

func TestThrottledInThreeConsecutiveMinutesGivesOneBurstAtEachLevel(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	// Two minutes: none. Many refusals in one minute are one minute.
	for minute := range 2 {
		for second := range 4 {
			c.Set(identityStart.Add(time.Duration(minute)*time.Minute + time.Duration(second)*10*time.Second))
			ingest(t, pool, r, throttled(c, "198.51.100.7"))
		}
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("two minutes fired %d", len(got))
	}
	c.Set(identityStart.Add(2*time.Minute + 5*time.Second))
	ingest(t, pool, r, throttled(c, "198.51.100.7"))
	got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst)
	// The key and its /24 are two groups: one burst each.
	if len(got) != 2 {
		t.Fatalf("%d bursts after three minutes, want 2 (key and prefix)", len(got))
	}
	var kinds []string
	for _, d := range got {
		if !hasLabel(d, "half:"+rules.HalfThrottled) || d.Canonical.Target != nil {
			t.Fatalf("burst %+v", d.Canonical)
		}
		for _, l := range d.Canonical.Signal.Labels {
			if strings.HasPrefix(l, "group:") {
				kinds = append(kinds, l)
			}
		}
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"group:client_key", "group:client_prefix"}) {
		t.Fatalf("groups %v", kinds)
	}
}

// A caller rotating addresses inside one /24 is one group at the prefix
// level.
func TestThrottledAcrossOnePrefixGivesOnePrefixBurst(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for minute := range 3 {
		c.Set(identityStart.Add(time.Duration(minute) * time.Minute))
		ingest(t, pool, r, throttled(c, fmt.Sprintf("198.51.100.%d", minute+1)))
	}
	got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst)
	if len(got) != 1 || !hasLabel(got[0], "group:client_prefix") {
		t.Fatalf("bursts %+v, want one at the prefix level", got)
	}
}

// Without trusted proxy CIDRs every request has the ingress's address: the
// client-keyed half counts and writes nothing, the account half still
// works, and the posture names the rule.
func TestWithoutTrustedClientKeysTheThrottledHalfIsOff(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 1)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	r.ev.SetClientKeysTrusted(false)
	for minute := range 4 {
		c.Set(identityStart.Add(time.Duration(minute) * time.Minute))
		ingest(t, pool, r, throttled(c, "198.51.100.7"))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 0 {
		t.Fatalf("the client-keyed half fired %d without trusted keys", len(got))
	}
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signal_counters WHERE rule_id = $1 AND member_id LIKE 'minute:%'`,
		securitysignal.TypeAuthnBurst).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d counter rows written by a half that is off", n)
	}
	posture := r.ev.Posture()
	if len(posture) != 1 || posture[0].Reason != rules.PostureClientKeyedRulesOff ||
		!slices.Contains(posture[0].Rules, securitysignal.TypeAuthnBurst) {
		t.Fatalf("posture %+v", posture)
	}
	for range 10 {
		ingest(t, pool, r, failedSignIn(c, 1, "198.51.100.7"))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 1 {
		t.Fatalf("the account half gave %d bursts, want 1", len(got))
	}
	r.ev.SetClientKeysTrusted(true)
	if posture := r.ev.Posture(); len(posture) != 0 {
		t.Fatalf("posture %+v with trusted keys", posture)
	}
}

// Two replicas over one database count one account once and write one
// burst.
func TestTwoReplicasWriteOneBurst(t *testing.T) {
	pool := newPool(t, 8)
	seedAccounts(t, pool, 1)
	c := newClock(identityStart)
	a, b := identityReplica(t, c, nil), identityReplica(t, c, nil)
	done := make(chan struct{})
	for _, r := range []replica{a, b} {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 10 {
				if err := ingestErr(pool, r, failedSignIn(c, 1, "198.51.100.7")); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	<-done
	<-done
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst); len(got) != 1 {
		t.Fatalf("two replicas wrote %d bursts, want 1", len(got))
	}
}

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
	if got[0].ProjectID != 0 || !hasLabel(got[0], "group:deployment") || got[0].Canonical.Target != nil {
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
SELECT h.rule_id, h.group_key, 'hist:' || w || ':' || m, 0, t, t, h.event_id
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

/* ── derived.authz_probe ─────────────────────────────────────────────────── */

func probeInput(c *clock, signalType string, project int64) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: c.Now(), Type: signalType, ProjectID: project,
		Disposition: securitysignal.DispositionRejected,
		Actor:       securitysignal.InputActor{Type: "user", UserID: 777, Role: "subject"},
	}
}

func crossTenant(c *clock, entity string, project int64) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeCrossTenant, project)
	in.Labels = []string{securitysignal.LabelReason + "foreign_entity"}
	if entity != "" {
		in.Labels = append(in.Labels, securitysignal.LabelEntity+"conversation:"+entity)
	}
	return in
}

func denied(c *clock, route int) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeAuthzDenied, 3)
	in.API = fmt.Sprintf("/api/v2/probe%d/{project_id}", route)
	return in
}

func escalation(c *clock) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeEscalationRefused, 3)
	in.AttributeValue = "escalation_forbidden"
	in.Labels = []string{securitysignal.LabelCode + "escalation_forbidden"}
	return in
}

func TestThreeForeignEntitiesInTenMinutesGiveOneProbe(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	one, two := uuid.NewString(), uuid.NewString()
	ingest(t, pool, r, crossTenant(c, one, 9))
	ingest(t, pool, r, crossTenant(c, one, 9)) // the same entity again
	ingest(t, pool, r, crossTenant(c, two, 9))
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("two entities fired %d", len(got))
	}
	c.Set(identityStart.Add(9 * time.Minute))
	ingest(t, pool, r, crossTenant(c, "", 12)) // a foreign project, no entity
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfCrossTenant) ||
		got[0].Canonical.Actor.ID != surrogateOf(t, pool, 777) {
		t.Fatalf("probes %+v", got)
	}
}

func TestTwentyDeniedRoutesGiveOneProbeAndOneRouteRepeatedGivesNone(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for range 25 {
		ingest(t, pool, r, denied(c, 0))
	}
	for n := 1; n <= 18; n++ {
		ingest(t, pool, r, denied(c, n))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("19 routes fired %d", len(got))
	}
	ingest(t, pool, r, denied(c, 19))
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfDenied) {
		t.Fatalf("probes %+v", got)
	}
}

func TestThreeRefusedEscalationsGiveOneProbeAndTheHalvesFireOncePerWindow(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for range 2 {
		ingest(t, pool, r, escalation(c))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("two escalations fired %d", len(got))
	}
	ingest(t, pool, r, escalation(c))
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfEscalation) {
		t.Fatalf("probes %+v", got)
	}
	// Another half reaching its threshold in the same window adds none.
	for _, e := range []string{uuid.NewString(), uuid.NewString(), uuid.NewString()} {
		ingest(t, pool, r, crossTenant(c, e, 9))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthzProbe)); n != 1 {
		t.Fatalf("%d probes in one window, want 1", n)
	}
	// Two principals never add up.
	other := escalation(c)
	other.Actor.UserID = 778
	ingest(t, pool, r, other)
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthzProbe)); n != 1 {
		t.Fatalf("another principal's one refusal fired: %d", n)
	}
}
