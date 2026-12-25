package rules_test

// derived.authn_burst (ADR-0058 decision 5, E2.8 #2367) as registered on
// Default, against PostgreSQL with the test clock: real ingest (the failed
// sign-in resolved to its account as the target) and real counters. Also
// the helpers of the identity rule tests. Skips without a database; no test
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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
SELECT lpad((500 + k)::text, 32, '0')::uuid, 'person' || k || '@example.com' FROM generate_series(1, $1) AS k`, n); err != nil {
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
	if d.Canonical.Target == nil || d.Canonical.Target.ID != surrogateOf(t, pool, objectids.UserIDFromTestNumber(501)) || d.Canonical.Target.Type != "user" {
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

func TestThrottledInThreeConsecutiveMinutesGivesOneBurstForBothLevels(t *testing.T) {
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
	// The key and its /24 both reach 3 minutes, and fire together on the
	// prefix: one incident is one burst.
	if len(got) != 1 {
		t.Fatalf("%d bursts after three minutes, want 1", len(got))
	}
	d := got[0]
	if !hasLabel(d, "half:"+rules.HalfThrottled) || d.Canonical.Target != nil ||
		!slices.ContainsFunc(d.Canonical.Signal.Labels, func(l string) bool { return strings.HasPrefix(l, "group:client_") }) {
		t.Fatalf("burst %+v", d.Canonical)
	}
	// More throttling in the same window adds none.
	c.Set(identityStart.Add(2*time.Minute + 30*time.Second))
	ingest(t, pool, r, throttled(c, "198.51.100.7"))
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthnBurst)); n != 1 {
		t.Fatalf("%d bursts in one window", n)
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

// Throttled refusals from 10 distinct /64s of one /48 are one client at the
// /48 level: the throttled half fires there after 3 consecutive minutes,
// and at no /64.
func TestThrottledFromTenSixtyFoursOfOneFortyEightFireAtTheFortyEight(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	n := 0
	for minute := range 3 {
		for range 4 {
			n++
			c.Set(identityStart.Add(time.Duration(minute)*time.Minute + time.Duration(n)*time.Second))
			ingest(t, pool, r, throttled(c, fmt.Sprintf("2001:db8:7:%x::/64", n%10)))
		}
	}
	got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst)
	if len(got) != 1 || !hasLabel(got[0], "group:client_prefix") || !hasLabel(got[0], "half:"+rules.HalfThrottled) {
		t.Fatalf("bursts %+v, want one at the /48 level", got)
	}
}
