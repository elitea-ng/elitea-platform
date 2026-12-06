package securitysignal

// platform.inspection_disabled (ADR-0058 E1.12, issue 2353) against a real
// PostgreSQL: with no guardrail detector, one signal per UTC day, also with
// two Main instances running the loop many times; none while a detector is
// configured. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"
	"time"
)

func TestInspectionDisabledOncePerDayAcrossTwoInstances(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	// The corpus may have seeded the baseline rows (a fresh template).
	if _, err := pool.Exec(ctx, `DELETE FROM gateway.governance_config WHERE type = 'guardrail'`); err != nil {
		t.Fatal(err)
	}
	clock := newTestClock(time.Date(2026, 12, 6, 0, 5, 0, 0, time.UTC))
	a := NewIngester(IngesterConfig{Keys: testKeys(), Now: clock.Now})
	b := NewIngester(IngesterConfig{Keys: testKeys(), Now: clock.Now})

	stored := 0
	for round := range 6 {
		for _, ing := range []*Ingester{a, b} {
			ok, err := ing.RaiseInspectionDisabled(ctx, pool)
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			if ok {
				stored++
			}
		}
		clock.Set(clock.Now().Add(5 * time.Minute))
	}
	if got := signalsOf(t, pool, TypeInspectionDisabled); len(got) != 1 || stored != 1 {
		t.Fatalf("day one: %d rows (%d stored), want one", len(got), stored)
	}
	s := signalsOf(t, pool, TypeInspectionDisabled)[0]
	if s.Severity != SeverityMedium || s.ProjectID != 0 {
		t.Fatalf("signal %+v, want medium in the platform partition", s)
	}

	// The next day: one more.
	clock.Set(time.Date(2026, 12, 7, 0, 1, 0, 0, time.UTC))
	for _, ing := range []*Ingester{a, b, a} {
		if _, err := ing.RaiseInspectionDisabled(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	if got := signalsOf(t, pool, TypeInspectionDisabled); len(got) != 2 {
		t.Fatalf("day two: %d rows, want two", len(got))
	}

	// A baseline row (a detector) is configured: nothing on the third day.
	if _, err := pool.Exec(ctx, `INSERT INTO gateway.governance_config (type, section, name, data, enabled)
		VALUES ('guardrail', 'governance', 'baseline-secrets-input',
		'{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "flag"}]}}'::jsonb, true)`); err != nil {
		t.Fatal(err)
	}
	clock.Set(time.Date(2026, 12, 8, 0, 1, 0, 0, time.UTC))
	if ok, err := a.RaiseInspectionDisabled(ctx, pool); err != nil || ok {
		t.Fatalf("with a detector: stored %v, %v", ok, err)
	}
	if got := signalsOf(t, pool, TypeInspectionDisabled); len(got) != 2 {
		t.Fatalf("with a detector: %d rows, want still two", len(got))
	}
}
