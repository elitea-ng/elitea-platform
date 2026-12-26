package repos

// The target of a call on the approval ledger (ADR-0044 amendment 2, issue
// 4592), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestPostgresApprovalLedgerRecordsTheResolvedTargetOfThePauseAndTheDecision(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	for _, phase := range []string{approvalPhasePause, approvalPhaseDecision} {
		entry := approvalEntryFor("int-target", approvalPathInterrupt, phase, ApprovalOutcomeApproved, "approve", objectids.UserIDFromTestNumber(42))
		if phase == approvalPhasePause {
			entry.Outcome, entry.Action, entry.ActorUserID = ApprovalOutcomePaused, "", objectids.UserID{}
		}
		entry.Call.ResolvedTarget = "github: acme/widgets"
		if !recordApprovalTx(t, pool, entry) {
			t.Fatalf("the %s row was not recorded", phase)
		}
	}
	var withTarget int
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_runtime.approval_ledger
WHERE interrupt_id LIKE 'int-target-%' AND resolved_target = 'github: acme/widgets'`).Scan(&withTarget); err != nil {
		t.Fatal(err)
	}
	if withTarget != 2 {
		t.Fatalf("%d rows hold the target, want the pause and the decision", withTarget)
	}
}

func TestPostgresApprovalLedgerRefusesALongResolvedTarget(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	entry := approvalEntryFor("int-long", approvalPathInterrupt, approvalPhasePause, ApprovalOutcomePaused, "", objectids.UserID{})
	entry.Call.ResolvedTarget = strings.Repeat("a", 513)
	// boundedText drops a target past 512 bytes: the row keeps none.
	recordApprovalTx(t, pool, entry)
	var target *string
	if err := pool.QueryRow(t.Context(), `
SELECT resolved_target FROM elitea_runtime.approval_ledger WHERE interrupt_id LIKE 'int-long-%'`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != nil {
		t.Fatalf("a long target was stored: %d bytes", len(*target))
	}
}
