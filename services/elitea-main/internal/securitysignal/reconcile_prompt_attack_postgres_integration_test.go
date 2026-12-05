package securitysignal

// The reconcile routine over prompt-attack verdict rows (ADR-0058 E1.6b,
// issue 2647, with E1.9a, issue 2350): a typed row (origin and found_in
// labels) is backfilled as the signal the gateway published; a row a
// gateway wrote before E1.6b (no origin label) gave no signal on the stream
// and is never backfilled, so an upgrade moves no reconciled counter (the
// reconciled-rate alert of #2637 stays quiet).

import (
	"context"
	"testing"
	"time"
)

func TestReconcileTypesPromptAttackRowsAndLeavesLegacyRowsSilent(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := &reconcileClock{now: now}
	old := now.Add(-10 * time.Minute)

	// Legacy rows: every shape a gateway before E1.6b wrote.
	for n, labels := range [][]string{
		{"confidence:medium", "prompt_injection", "slot:prompt_injection"},
		{"confidence:medium", "prompt_injection"},
		{"claimed_part:envelope", "confidence:medium", "prompt_injection", "slot:prompt_injection"},
		{"claimed_part:tool_result", "confidence:medium", "prompt_injection", "slot:prompt_injection"},
	} {
		insertVerdict(t, pool, old, reconcileID(40+n), 140+n, "http", "flagged", labels)
		insertVerdict(t, pool, old, reconcileID(50+n), 150+n, "azure_content_safety", "blocked", labels)
	}
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	r := newTestReconciler(t, pool, ing, clock)
	round, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Backfilled != 0 || ing.Metrics().reconciled.Load() != 0 {
		t.Fatalf("legacy prompt-attack rows: round %+v, reconciled counter %d; want nothing", round, ing.Metrics().reconciled.Load())
	}
	if n := countSignals(t, pool, `signal_type LIKE 'content.%'`); n != 0 {
		t.Fatalf("%d signals from legacy rows", n)
	}

	// Typed rows the stream dropped: backfilled once, typed as published.
	insertVerdict(t, pool, old, reconcileID(60), 160, "http", "flagged",
		[]string{"confidence:medium", "found_in:envelope", "origin:server", "prompt_injection", "slot:prompt_injection"})
	insertVerdict(t, pool, old, reconcileID(61), 161, "http", "blocked",
		[]string{"confidence:medium", "found_in:envelope", "found_in:user_turn", "origin:server", "prompt_injection", "slot:prompt_injection"})
	insertVerdict(t, pool, old, reconcileID(62), 162, "http", "flagged",
		[]string{"claimed_part:envelope", "confidence:medium", "found_in:user_turn", "origin:client", "prompt_injection", "slot:prompt_injection"})
	clock.add(time.Minute)
	round, err = r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Backfilled != 3 || ing.Metrics().reconciled.Load() != 3 {
		t.Fatalf("typed rows: round %+v, reconciled %d; want 3", round, ing.Metrics().reconciled.Load())
	}
	// The rows' user is not in this database, so the actor is unknown here;
	// the actor role of each cell is tested without a database
	// (TestReconciledPromptAttackEqualsTheGatewayForEveryCell).
	for id, want := range map[string]struct{ typ, origin string }{
		reconcileID(60): {"content.prompt_injection", "server"},
		reconcileID(61): {"content.jailbreak", "server"},
		reconcileID(62): {"content.jailbreak", "client"},
	} {
		where := `event_id = $1::uuid AND signal_type = $2 AND ` + reconciledSQL +
			` AND convert_from(canonical, 'UTF8')::jsonb #>> '{signal,origin}' = $3`
		if n := countSignals(t, pool, where, id, want.typ, want.origin); n != 1 {
			t.Errorf("%s: %d reconciled rows of %+v", id, n, want)
		}
	}
}
