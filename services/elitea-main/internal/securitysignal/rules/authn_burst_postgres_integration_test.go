package rules_test

// derived.authn_burst over what reaches the rules in production (E2.8
// #2367): the pre-authentication aggregation of the buffer, coalescing in
// the ledger, and two replicas over one database.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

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

// Rules count raw signals: 10 equal failures that coalesce into fewer
// ledger rows still fire the burst.
func TestTenFailuresThatCoalesceStillFireTheBurst(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 1)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for n := range 10 {
		c.Set(identityStart.Add(time.Duration(n) * time.Second))
		ingest(t, pool, r, failedSignIn(c, 1, "198.51.100.7"))
	}
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = $1`,
		securitysignal.TypeAuthnFailed).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows >= 10 {
		t.Fatalf("%d ledger rows: the failures did not coalesce, the test proves nothing", rows)
	}
	got := derivedSignals(t, pool, securitysignal.TypeAuthnBurst)
	if len(got) != 1 || got[0].Canonical.Signal.Count != 10 || len(got[0].Canonical.Signal.Folded) != 10 {
		t.Fatalf("bursts %+v over %d ledger rows, want one listing the 10 failures", got, rows)
	}
}

// A fast spray from one client inside one second names a different account
// in each signal. The aggregation folds only equal signals, so each account
// stays its own entry and the spray counts every one of them.
func TestAFastSprayFromOneClientInOneSecondCountsEveryAccount(t *testing.T) {
	pool := newPool(t, 4)
	seedAccounts(t, pool, 25)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: r.ing, DB: pool, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go buffer.Run(ctx)
	for k := 1; k <= 25; k++ {
		if !buffer.Offer(securitysignal.BudgetPreAuth, failedSignIn(c, k, "198.51.100.7")) {
			t.Fatal("offer refused")
		}
	}
	if err := buffer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// It fires on the 20th distinct account (the first-week floor).
	if got := derivedSignals(t, pool, securitysignal.TypeAuthnSpray); len(got) != 1 || got[0].Canonical.Signal.Count != 20 {
		t.Fatalf("sprays %+v, want one at the 20th account", got)
	}
}
