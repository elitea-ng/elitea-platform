package repos

// The guardrail outcome vocabulary (issue 2487) against a REAL migrated
// database: the CHECKs of gateway.guardrail_verdicts hold the package's
// values, and the agent scorecard counts exactly the hit outcomes. It SKIPS
// without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

var checkValue = regexp.MustCompile(`'([a-z_]+)'`)

// TestGuardrailVerdictChecksAreTheVocabulary reads the action and outcome
// CHECKs from pg_constraint and fails when they differ from the package.
func TestGuardrailVerdictChecksAreTheVocabulary(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	for constraint, want := range map[string][]string{
		"guardrail_verdicts_action_check":  guardrailoutcome.Actions(),
		"guardrail_verdicts_outcome_check": guardrailoutcome.Outcomes(),
	} {
		var def string
		if err := pool.QueryRow(ctx, `
SELECT pg_get_constraintdef(oid) FROM pg_constraint
 WHERE conrelid = 'gateway.guardrail_verdicts'::regclass AND conname = $1`, constraint).Scan(&def); err != nil {
			t.Fatalf("read %s: %v", constraint, err)
		}
		var got []string
		for _, m := range checkValue.FindAllStringSubmatch(def, -1) {
			got = append(got, m[1])
		}
		slices.Sort(got)
		sortedWant := slices.Sorted(slices.Values(want))
		if !slices.Equal(got, sortedWant) {
			t.Fatalf("%s holds %v (%s); libs/go/guardrailoutcome has %v", constraint, got, def, sortedWant)
		}
	}
}

// TestScorecardHitDecisionPerOutcome: one verdict of each outcome on a run
// of the agent, one scorecard pass per case; the hit count is 1 exactly for
// the hit outcomes (flagged, warned, masked, blocked, error_closed) and 0 for
// pass and error_open.
func TestScorecardHitDecisionPerOutcome(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchemaIn(t, pool, auditedProject)
	now := time.Now().UTC()
	store := workforceStore(t, pool, &now)
	ctx := context.Background()
	const app int64 = 991721
	seedWorkforceAgent(t, pool, app, "medium", `{}`)
	seedEgressExecution(t, pool, "exec-hit-2487", wfProject, wfApp(app))
	want := map[string]int{
		guardrailoutcome.Pass: 0, guardrailoutcome.Flagged: 1, guardrailoutcome.Warned: 1,
		guardrailoutcome.Masked: 1, guardrailoutcome.Blocked: 1, guardrailoutcome.ErrorOpen: 0,
		guardrailoutcome.ErrorClosed: 1,
	}
	for _, outcome := range guardrailoutcome.Outcomes() {
		hits, ok := want[outcome]
		if !ok {
			t.Fatalf("outcome %q has no recorded hit decision in this test", outcome)
		}
		wfExec(t, pool, `DELETE FROM gateway.guardrail_verdicts WHERE execution_id = 'exec-hit-2487'`)
		wfExec(t, pool, `
INSERT INTO gateway.guardrail_verdicts (project_id, user_id, execution_id, route, stage, row_name, detector,
       detector_type, action, outcome, fail_mode, labels)
VALUES ($1, '00000000-0000-0000-0000-000000000008', 'exec-hit-2487', '/llm/v1/chat/completions', 'input', 'row', 'd', 'regex', 'block', $2, 'closed', '{}')`,
			wfProject, outcome)
		now = time.Now().UTC().Add(time.Minute)
		if _, err := store.ScorecardPass(ctx); err != nil {
			t.Fatalf("%s: pass: %v", outcome, err)
		}
		cards, err := store.Scorecards(ctx, wfProject, objectids.ApplicationIDFromTestNumber(uint64(app)), 7)
		if err != nil || len(cards) != 1 {
			t.Fatalf("%s: cards = %+v %v", outcome, cards, err)
		}
		if got := cards[0].GuardrailHits30d; got != hits {
			t.Errorf("outcome %q: %d guardrail hits, want %d", outcome, got, hits)
		}
	}
}
