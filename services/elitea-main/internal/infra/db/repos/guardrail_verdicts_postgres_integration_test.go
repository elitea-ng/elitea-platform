package repos

// The guardrail verdicts of a run (ADR-0043 decision 1, migration 0214)
// against a REAL migrated database. It SKIPS without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
)

func TestGuardrailVerdictsReadByRunAndProject(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO gateway.guardrail_verdicts
       (project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome,
        fail_mode, labels, findings, max_score, latency_ms, runs)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gv-1', '/llm/v1/chat/completions', 'output', 'no-secrets', 'secrets', 'secrets', 'mask', 'masked',
        'closed', '{github-token}', 1, 0, 4, 3),
       ('00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000008', 'exec-gv-1', '/llm/v1/chat/completions', 'input', 'other-project', 'secrets', 'secrets', 'block', 'pass',
        'closed', '{}', 0, 0, 1, 1)`); err != nil {
		t.Fatalf("seed verdicts: %v", err)
	}
	// The table refuses an outcome the gateway never writes.
	if _, err := pool.Exec(ctx, `INSERT INTO gateway.guardrail_verdicts (stage, action, outcome, fail_mode)
VALUES ('output', 'mask', 'leaked', 'closed')`); err == nil {
		t.Fatal("an unknown outcome was stored")
	}
	verdicts, err := store.GuardrailVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), "exec-gv-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(verdicts) != 1 {
		t.Fatalf("verdicts = %+v; want the one of project 3", verdicts)
	}
	v := verdicts[0]
	if v.Outcome != "masked" || v.Row != "no-secrets" || len(v.Labels) != 1 || v.Labels[0] != "github-token" || v.Runs != 3 {
		t.Fatalf("verdict = %+v", v)
	}
}

// TestGuardrailNoticeVerdictsKeepOnlyWhatTheChatReports pins migration 0247
// (warn and warned are accepted) and the notice read: only blocked, masked,
// warned and error_closed verdicts of the run and project come back.
func TestGuardrailNoticeVerdictsKeepOnlyWhatTheChatReports(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO gateway.guardrail_verdicts
       (project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-1', '/llm/v1/chat/completions', 'input', 'heads-up', 'pii', 'personal_data', 'warn', 'warned', 'open', '{email}'),
       ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-1', '/llm/v1/chat/completions', 'input', 'audit', 'regex', 'regex', 'flag', 'flagged', 'open', '{x}'),
       ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-1', '/llm/v1/chat/completions', 'input', 'ok', 'pii', 'personal_data', 'mask', 'pass', 'closed', '{}'),
       ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-1', '/llm/v1/chat/completions', 'input', 'cloud', 'azure', 'azure_content_safety', 'block', 'error_closed', 'closed', '{detector_error}'),
       ('00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000008', 'exec-gn-1', '/llm/v1/chat/completions', 'input', 'other', 'pii', 'personal_data', 'warn', 'warned', 'open', '{email}')`); err != nil {
		t.Fatalf("seed verdicts (the warn action and warned outcome need migration 0247): %v", err)
	}
	got, err := store.GuardrailNoticeVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(8), "exec-gn-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Outcome != "warned" || got[0].Row != "heads-up" || got[1].Outcome != "error_closed" {
		t.Fatalf("notices = %+v", got)
	}
	// Another user of the same project reads nothing of this run.
	if other, err := store.GuardrailNoticeVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(9), "exec-gn-1", 10); err != nil || len(other) != 0 {
		t.Fatalf("another user's notices = %+v, %v", other, err)
	}
	// Many requests aggregate into one group per entry, with the distinct labels,
	// and a late blocking outcome is not cut off by a small limit.
	for i := 0; i < 30; i++ {
		if _, err := pool.Exec(ctx, `INSERT INTO gateway.guardrail_verdicts
(project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-2', '/llm', 'input', 'pii', 'pii', 'personal_data', 'mask', 'masked', 'closed', $1)`, []string{"email", "iban"}[i%2:i%2+1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gateway.guardrail_verdicts
(project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-gn-2', '/llm', 'input', 'keys', 'secrets', 'secrets', 'block', 'blocked', 'closed', '{jwt}')`); err != nil {
		t.Fatal(err)
	}
	grouped, err := store.GuardrailNoticeVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(8), "exec-gn-2", 5)
	if err != nil || len(grouped) != 2 {
		t.Fatalf("grouped = %+v, %v", grouped, err)
	}
	if g := grouped[0]; g.Row != "pii" || g.Requests != 30 || len(g.Labels) != 2 || g.Labels[0] != "email" || g.Labels[1] != "iban" {
		t.Fatalf("pii group = %+v", g)
	}
	if grouped[1].Outcome != "blocked" {
		t.Fatalf("blocked group = %+v", grouped[1])
	}
}

// TestGuardrailVerdictReadsCountADuplicateEventIDOnce pins the #2342 decision:
// the gateway may write a verdict twice with the same event_id after an
// INSERT whose outcome was unknown, and the readers show it once. Rows with
// no event_id (written before migration 0302) stay distinct by their row id.
func TestGuardrailVerdictReadsCountADuplicateEventIDOnce(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const seed = `INSERT INTO gateway.guardrail_verdicts
(project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-dup-1', '/llm', 'input', 'keys', 'secrets', 'secrets', 'block', 'blocked', 'closed', '{jwt}', $1::uuid)`
	for _, id := range []any{"6f1c2a4e-0000-4000-8000-000000000001", "6f1c2a4e-0000-4000-8000-000000000001", nil, nil} {
		if _, err := pool.Exec(ctx, seed, id); err != nil {
			t.Fatalf("seed verdicts (event_id needs migration 0302): %v", err)
		}
	}
	listed, err := store.GuardrailVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), "exec-dup-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 3 {
		t.Fatalf("listed %d verdicts, want 3 (the duplicate once, both id-less rows)", len(listed))
	}
	notices, err := store.GuardrailNoticeVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(8), "exec-dup-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || notices[0].Requests != 3 {
		t.Fatalf("notices = %+v, want one group of 3 requests", notices)
	}
}

// A notice group keeps its EARLIEST event ids (ADR-0058 E6.1b review): the
// first verdict's signal opened the ledger row or window, so a run blocked
// more often than maxNoticeEventIDs still hands the reference lookup the id
// that resolves, whatever the ids' text order.
func TestGuardrailNoticeVerdictsKeepTheEarliestEventIDs(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const seed = `INSERT INTO gateway.guardrail_verdicts
(project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id, occurred_at)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000008', 'exec-many-1', '/llm', 'input', 'keys', 'secrets', 'secrets', 'block', 'blocked', 'closed', '{jwt}', $1::uuid,
        now() - make_interval(secs => $2))`
	// The earliest event has the LARGEST id in text order.
	first := "ffffffff-0000-4000-8000-000000000000"
	if _, err := pool.Exec(ctx, seed, first, 1000); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for n := range 2 * maxNoticeEventIDs {
		if _, err := pool.Exec(ctx, seed, fmt.Sprintf("00000000-0000-4000-8000-%012d", n), 500-n); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	notices, err := store.GuardrailNoticeVerdicts(ctx, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(8), "exec-many-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || len(notices[0].EventIDs) != maxNoticeEventIDs || notices[0].EventIDs[0] != first {
		t.Fatalf("notices = %+v, want the earliest %d event ids, %s first", notices, maxNoticeEventIDs, first)
	}
	if notices[0].Requests != 2*maxNoticeEventIDs+1 {
		t.Fatalf("requests = %d", notices[0].Requests)
	}
}
