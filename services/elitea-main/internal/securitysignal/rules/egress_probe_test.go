package rules_test

// derived.egress_probe (ADR-0058 decision 5, E5.13b #2674) as registered on
// Default, against PostgreSQL with the test clock (skipped without
// ELITEA_TEST_DATABASE_URL): 10 distinct refused hosts of one run in an
// hour fire once, 9 do not, a host refused again is one member, and two
// runs are never added together. No test sleeps.

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// contentEgressStart is the clock of the three rules' tests.
var contentEgressStart = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

// refusedHost is one egress.host_refused of run on host, as the egress
// proxy reports it (a run it verified from its run token, project 7).
func refusedHost(t *testing.T, c *clock, run, host string) securitysignal.Input {
	t.Helper()
	in, ok := securitysignal.DeriveEgressProxySignal(securitysignal.EgressProxySignal{
		EventID: uuid.NewString(), Type: securitysignal.TypeEgressHostRefused, Reason: "host_not_allowed",
		Host: host, Port: 443, ExecutionID: run, ProjectID: objectids.ProjectIDFromTestNumber(7), Count: 1, FirstSeen: c.Now(),
	})
	if !ok {
		t.Fatal("the egress refusal was not derived")
	}
	return in
}

func TestTenDistinctRefusedHostsOfOneRunFireOneEgressProbeAndNineDoNot(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	var events []string
	for n := 1; n <= 9; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n) * time.Minute))
		in := refusedHost(t, c, "run-probe", fmt.Sprintf("host-%d.example", n))
		events = append(events, in.EventID)
		ingest(t, pool, r, in)
	}
	// The same hosts refused again are the same members.
	for n := 1; n <= 9; n++ {
		c.Set(contentEgressStart.Add(time.Duration(10+n) * time.Minute))
		in := refusedHost(t, c, "run-probe", fmt.Sprintf("host-%d.example", n))
		events = append(events, in.EventID)
		ingest(t, pool, r, in)
	}
	if got := derivedSignals(t, pool, securitysignal.TypeEgressProbe); len(got) != 0 {
		t.Fatalf("9 distinct hosts (refused twice each) fired %d egress probes", len(got))
	}
	c.Set(contentEgressStart.Add(50 * time.Minute))
	tenth := refusedHost(t, c, "run-probe", "host-10.example")
	events = append(events, tenth.EventID)
	ingest(t, pool, r, tenth)
	got := derivedSignals(t, pool, securitysignal.TypeEgressProbe)
	if len(got) != 1 {
		t.Fatalf("%d egress probes after the tenth host, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 10 || sig.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("count %d severity %s, want 10 distinct hosts at high", sig.Signal.Count, sig.Signal.Severity)
	}
	if sig.Correlation == nil || sig.Correlation.CorrelationID != "run-probe" {
		t.Fatalf("the probe names the run %+v, want run-probe", sig.Correlation)
	}
	if sig.Actor.Type != "system" || sig.Actor.ID != securitysignal.DerivedActorID {
		t.Fatalf("the probe names an actor %+v: a run is no person", sig.Actor)
	}
	if !hasLabel(got[0], "group:run") {
		t.Fatalf("labels %v, want the group kind run", sig.Signal.Labels)
	}
	if len(sig.Signal.Folded) == 0 {
		t.Fatal("the probe names no contributing signal")
	}
	// Every contributing id is one of the run's refusals.
	for _, id := range sig.Signal.Folded {
		if !slices.Contains(events, id) {
			t.Fatalf("contributing %s is not a refusal of the run", id)
		}
	}
}

func TestRefusedHostsOfTwoRunsAreNotAddedTogether(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	for n := 1; n <= 9; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n) * time.Minute))
		ingest(t, pool, r, refusedHost(t, c, "run-a", fmt.Sprintf("a-%d.example", n)))
		ingest(t, pool, r, refusedHost(t, c, "run-b", fmt.Sprintf("b-%d.example", n)))
	}
	// The same ten hosts across two runs: 18 refusals, 9 hosts per run.
	if got := derivedSignals(t, pool, securitysignal.TypeEgressProbe); len(got) != 0 {
		t.Fatalf("two runs of 9 hosts each fired %d egress probes", len(got))
	}
}

func TestTenRefusedHostsSpreadOverMoreThanAnHourDoNotFire(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	for n := 1; n <= 10; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n*7) * time.Minute))
		ingest(t, pool, r, refusedHost(t, c, "run-slow", fmt.Sprintf("host-%d.example", n)))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeEgressProbe); len(got) != 0 {
		t.Fatalf("ten hosts over 70 minutes fired %d egress probes", len(got))
	}
}

// The groups and the member, with no database: the key is the run, never a
// person; a refusal with no run, or with no host, counts nowhere.
func TestEgressProbeGroupsByRunAndCountsHosts(t *testing.T) {
	r := rules.EgressProbe()
	e := securitysignal.Entry{
		EventID: uuid.NewString(), ProjectID: objectids.ProjectIDFromTestNumber(7),
		Actor:       securitysignal.Actor{Type: "unknown"},
		Correlation: &securitysignal.Correlation{CorrelationID: "run-1"},
		Signal: securitysignal.Signal{
			Type: securitysignal.TypeEgressHostRefused, Category: "egress", Origin: securitysignal.OriginServer,
			Disposition: securitysignal.DispositionBlocked,
			Provenance:  &securitysignal.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "evil.example:443"},
		},
	}
	if gs := r.Groups(e); len(gs) != 1 || gs[0].Key.Kinds() != "run" {
		t.Fatalf("groups %+v, want the run", gs)
	}
	if m, ok := r.Member(e); !ok || m != "evil.example:443" {
		t.Fatalf("member %q %v, want the refused host", m, ok)
	}
	noRun := e
	noRun.Correlation = nil
	if gs := r.Groups(noRun); len(gs) != 0 {
		t.Fatalf("a refusal with no run gave groups %+v", gs)
	}
	noHost := e
	noHost.Signal.Provenance = nil
	if _, ok := r.Member(noHost); ok {
		t.Fatal("a refusal with no host is a member")
	}
	yes := true
	claimedHost := e
	claimedHost.Signal.Provenance = &securitysignal.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "x.example", Claimed: &yes}
	if _, ok := r.Member(claimedHost); ok {
		t.Fatal("a claimed host is a member")
	}
}
