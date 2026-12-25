package audit_test

// The scheduled chain verifier over the audit trail chain (ADR-0058 E3.12,
// issue 2386): a changed row raises platform.chain_broken with the label
// chain:audit_trail, and a row whose e-mail was erased through its recorded
// exception (E11.1c) raises none. Runs when ELITEA_TEST_DATABASE_URL is set.
//
// The verifier's raise is captured here; that the signal reaches the ledger
// is shown by securitysignal's chain_verifier_postgres_integration_test.go.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// auditTrailVerifier verifies the audit trail chain of db only, at hour.
func auditTrailVerifier(t *testing.T, db securitysignal.TxBeginner, hour int, raised *[]securitysignal.Input) *securitysignal.ChainVerifier {
	t.Helper()
	var checks []securitysignal.ChainCheck
	for _, c := range securitysignal.ChainChecks(db, nil) {
		if c.Chain == securitysignal.ChainAuditTrail {
			checks = append(checks, c)
		}
	}
	if len(checks) != 1 {
		t.Fatalf("%d audit trail checks, want 1", len(checks))
	}
	at := time.Date(2026, 12, 9, hour, 0, 0, 0, time.UTC)
	return &securitysignal.ChainVerifier{
		Checks: checks,
		Raise: func(_ context.Context, in securitysignal.Input) error {
			*raised = append(*raised, in)
			return nil
		},
		Now:    func() time.Time { return at },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// passEveryHour runs the audit trail check once per hour of a day: once in
// full (the chain's slice) and 23 times by its newest rows.
func passEveryHour(t *testing.T, db securitysignal.TxBeginner) []securitysignal.Input {
	t.Helper()
	var raised []securitysignal.Input
	for hour := range securitysignal.ChainSliceCount {
		got, err := auditTrailVerifier(t, db, hour, &raised).Pass(context.Background())
		if err != nil || got.Errors != 0 || got.Checked != 1 {
			t.Fatalf("pass at hour %d: %s, %v", hour, got, err)
		}
	}
	return raised
}

func TestTheScheduledVerifierRaisesChainBrokenForAChangedAuditTrailRow(t *testing.T) {
	pool := audit.NewChainPoolForTest(t, 4)
	now := time.Now().UTC()
	ids := make([]int64, 5)
	for i := range ids {
		ids[i] = audit.InsertRowForTest(t, pool, fmt.Sprintf("POST /x/%d", i+1), now.Add(time.Duration(i)*time.Second))
	}
	if raised := passEveryHour(t, pool); len(raised) != 0 {
		t.Fatalf("an intact chain raised %d signals", len(raised))
	}

	audit.PastTheGuardForTest(t, pool, `UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = $1`, ids[2])
	raised := passEveryHour(t, pool)
	if len(raised) != securitysignal.ChainSliceCount {
		t.Fatalf("%d signals over %d passes, want one per pass", len(raised), securitysignal.ChainSliceCount)
	}
	in := raised[0]
	want := []string{"chain:audit_trail", "reason:verify_failed", "partition:" + audit.ChainPartition, "sequence:3"}
	if in.Type != securitysignal.TypeChainBroken || !slices.Equal(in.Labels, want) {
		t.Fatalf("signal %s %v, want %s %v", in.Type, in.Labels, securitysignal.TypeChainBroken, want)
	}
}

func TestTheScheduledVerifierRaisesNothingForAnErasedAuditTrailRow(t *testing.T) {
	pool := audit.NewChainPoolForTest(t, 4)
	ctx := context.Background()
	audit.ChainV1RowsForTest(t, pool, func() {
		audit.InsertPersonRowForTest(t, pool, "POST /before", 3, "keep@example.com", "", 0, "")
		audit.InsertPersonRowForTest(t, pool, "POST /erased", 7, "Ana@Example.com", "", 0, "")
		audit.InsertPersonRowForTest(t, pool, "POST /after", 3, "keep@example.com", "", 0, "")
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	audit.MapPersonForTest(t, pool, 7, audit.AnaGUIDForTest)
	result, err := audit.ErasePerson(ctx, tx, audit.AnaGUIDForTest, "ana@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if result.Deferred || result.Rows != 1 {
		t.Fatalf("ErasePerson = %+v, want one row erased", result)
	}
	if raised := passEveryHour(t, pool); len(raised) != 0 {
		t.Fatalf("an erased row raised %d signals: %v", len(raised), raised[0].Labels)
	}
}
