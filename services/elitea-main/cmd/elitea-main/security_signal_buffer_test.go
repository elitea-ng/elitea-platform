package main

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// failingBeginner refuses every transaction: the final drain of an offered
// signal fails and is counted, and stop still returns.
type failingBeginner struct{ begun chan struct{} }

func (f failingBeginner) Begin(context.Context) (pgx.Tx, error) {
	select {
	case f.begun <- struct{}{}:
	default:
	}
	return nil, context.Canceled
}

// The composition root starts the request-path buffer over the ingester it
// installed (ADR-0058 E0.6a, #2330) and its stop drains it.
func TestStartSecuritySignalBufferDrainsAndStops(t *testing.T) {
	if b, stop := startSecuritySignalBuffer(context.Background(), nil, failingBeginner{}, slog.Default()); b != nil {
		t.Fatal("a buffer without the installed signals")
	} else {
		stop()
	}
	s := &securitySignals{ingester: securitysignal.NewIngester(securitysignal.IngesterConfig{})}
	var nilPool *pgxpool.Pool
	if b, stop := startSecuritySignalBuffer(context.Background(), s, nilPool, slog.Default()); b != nil {
		t.Fatal("a buffer over a nil pool")
	} else {
		stop()
	}
	db := failingBeginner{begun: make(chan struct{}, 1)}
	buffer, stop := startSecuritySignalBuffer(context.Background(), s, db, slog.Default())
	if buffer == nil {
		t.Fatal("no buffer")
	}
	if buffer.Capacity(securitysignal.BudgetAuthenticated) != securitysignal.DefaultAuthenticatedBudget ||
		buffer.Capacity(securitysignal.BudgetPreAuth) != securitysignal.DefaultPreAuthBudget {
		t.Fatal("the buffer does not have the default budgets")
	}
	if !buffer.Offer(securitysignal.BudgetAuthenticated, securitysignal.Input{Type: "access.cross_tenant"}) {
		t.Fatal("offer refused")
	}
	stop()
	select {
	case <-db.begun:
	default:
		t.Fatal("the offered signal was never drained")
	}
	if buffer.Offer(securitysignal.BudgetAuthenticated, securitysignal.Input{}) {
		t.Fatal("an offer after stop was accepted")
	}
}
