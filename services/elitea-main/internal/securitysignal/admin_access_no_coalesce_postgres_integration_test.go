package securitysignal

// The three R1.6 types never coalesce (Type.NoCoalesce, issue #2510): each
// access change is its own ledger row with its own severity, on the single
// and the batch ingest paths, and a redelivery of the same event id still
// returns the stored row. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// fixedClockIngester ingests every signal at one instant, so all of them
// fall in one coalescing window.
func fixedClockIngester() *Ingester {
	at := time.Date(2026, 12, 2, 10, 0, 30, 0, time.UTC)
	return NewIngester(IngesterConfig{Keys: testKeys(), Now: func() time.Time { return at }})
}

// roleChangeInput is the signal of one role change by user 7, with its own
// audit event id.
func roleChangeInput(t *testing.T, auditEventID string, c securityaudit.AccessChange) Input {
	t.Helper()
	e := accessEvent("user", "9", 0, c)
	e.ID = auditEventID
	in, ok := DeriveAdminAccessSignal(e)
	if !ok {
		t.Fatal("no signal")
	}
	return in
}

func countWindows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_windows`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func helpdeskAssigned(elevation string) securityaudit.AccessChange {
	return securityaudit.AccessChange{Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
		After: []string{"helpdesk"}, ElevationID: elevation}
}

func TestTwoRoleChangesByOneActorInAWindowKeepTwoRows(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := fixedClockIngester()
	first := roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000a001", helpdeskAssigned(""))
	second := roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000a002", securityaudit.AccessChange{
		Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
		Before: []string{"helpdesk"}, After: []string{"auditor", "helpdesk"}})
	a, outA := ingestOne(t, pool, ing, first)
	b, outB := ingestOne(t, pool, ing, second)
	if outA.Coalesced || outB.Coalesced || a.ID == 0 || b.ID == 0 || a.ID == b.ID {
		t.Fatalf("rows %d/%d outcomes %+v %+v, want two ledger rows", a.ID, b.ID, outA, outB)
	}
	if n := countSignals(t, pool, `signal_type = $1`, TypeAdminRoleChanged); n != 2 {
		t.Fatalf("%d rows, want 2", n)
	}
	if n := countWindows(t, pool); n != 0 {
		t.Fatalf("%d coalescing windows, want none", n)
	}
}

func TestAMediumThenABreakGlassChangeKeepTheirOwnRowsAndSeverity(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := fixedClockIngester()
	medium := roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000b001", helpdeskAssigned(""))
	critical := roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000b002", helpdeskAssigned("0193a3f1-0000-7000-8000-0000000000e1"))
	m, _ := ingestOne(t, pool, ing, medium)
	c, out := ingestOne(t, pool, ing, critical)
	if out.Coalesced || c.ID == 0 {
		t.Fatalf("the break_glass change was folded: %+v", out)
	}
	if got := canonicalOf(t, m).Signal.Severity; got != SeverityMedium {
		t.Fatalf("first row %s, want medium", got)
	}
	if got := canonicalOf(t, c).Signal.Severity; got != SeverityCritical {
		t.Fatalf("second row %s, want critical", got)
	}
}

func TestARedeliveredAdminAccessSignalReturnsTheStoredRow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := fixedClockIngester()
	in := roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000c001", helpdeskAssigned(""))
	first, _ := ingestOne(t, pool, ing, in)
	again, out := ingestOne(t, pool, ing, in)
	if !out.Duplicate || out.Coalesced || again.ID != first.ID || again.Hash != first.Hash {
		t.Fatalf("redelivery %+v row %d, want the stored row %d", out, again.ID, first.ID)
	}
	if n := countSignals(t, pool, `signal_type = $1`, TypeAdminRoleChanged); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

func TestTheBatchPathNeverCoalescesAdminAccessSignals(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := fixedClockIngester()
	inputs := []Input{
		roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000d001", helpdeskAssigned("")),
		roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000d002", helpdeskAssigned("0193a3f1-0000-7000-8000-0000000000e2")),
		roleChangeInput(t, "0193a3f1-0000-7000-8000-00000000d003", helpdeskAssigned("")),
	}
	var results []BatchResult
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		results, err = ing.IngestBatch(context.Background(), tx, inputs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for n, r := range results {
		if r.Err != nil || r.Outcome.Coalesced || r.Row.ID == 0 || seen[r.Row.ID] {
			t.Fatalf("input %d: %+v, want its own ledger row", n, r)
		}
		seen[r.Row.ID] = true
	}
	if got := canonicalOf(t, results[1].Row).Signal.Severity; got != SeverityCritical {
		t.Fatalf("the break_glass input is %s", got)
	}
	if n := countWindows(t, pool); n != 0 {
		t.Fatalf("%d coalescing windows, want none", n)
	}
	// A redelivery of the batch returns the stored rows.
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		again, err := ing.IngestBatch(context.Background(), tx, inputs)
		for n, r := range again {
			if !r.Outcome.Duplicate || r.Row.ID != results[n].Row.ID {
				t.Errorf("redelivered input %d: %+v", n, r)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
