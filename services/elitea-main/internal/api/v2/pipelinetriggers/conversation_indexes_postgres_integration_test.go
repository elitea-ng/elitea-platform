package pipelinetriggers_test

// The checks that read the conversations a schedule or a trigger made use the
// indexes of tenant 0286, on 100,000 conversations (ADR-0078, issue 4877).
// Each plan is read as a REUSED plan (force_generic_plan), which is the plan a
// prepared statement settles on after a few runs and the one that cannot use a
// partial index whose predicate is hidden behind a bound parameter.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

func seedConversationsAndGroups(t *testing.T, pool *pgxpool.Pool, schema string) {
	t.Helper()
	ctx := context.Background()
	// 100,000 conversations, 2,000 of them made by a schedule or a trigger.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (id, name, is_private, author_id, meta, source, created_at)
SELECT gen_random_uuid(), 'c' || g, true, $1::uuid,
       CASE WHEN g %% 50 = 0
            THEN jsonb_build_object('schedule_id', 'schedule-' || g, 'trigger_id', 'trigger-' || (g %% 400))
            ELSE '{}'::jsonb END,
       CASE WHEN g %% 50 = 0 THEN 'pipeline_trigger' ELSE 'elitea' END,
       now() AT TIME ZONE 'UTC'
  FROM generate_series(1, 100000) AS g`, schema), ownerUserID); err != nil {
		t.Fatalf("seed conversations: %v", err)
	}
	// 100,000 message groups, a hundred of them streaming: what a project that
	// has run for a while holds.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_participants (id, entity_name, entity_meta)
VALUES ('30000000-0000-4000-8000-000000000001', 'toolkit', '{}'::jsonb)`, schema)); err != nil {
		t.Fatalf("seed participant: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group (id, conversation_id, author_participant_id, is_streaming, meta, created_at)
SELECT gen_random_uuid(), conversation.id, '30000000-0000-4000-8000-000000000001', (numbered.n %% 1000 = 0), '{}'::jsonb,
       now() AT TIME ZONE 'UTC'
  FROM (SELECT id, row_number() OVER () AS n FROM %[1]s.chat_conversations) AS numbered
  JOIN %[1]s.chat_conversations AS conversation ON conversation.id = numbered.id`, schema)); err != nil {
		t.Fatalf("seed message groups: %v", err)
	}
	for _, table := range []string{"chat_conversations", "chat_message_group"} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`ANALYZE %s.%s`, schema, table)); err != nil {
			t.Fatal(err)
		}
	}
}

// plan returns the generic plan of sql, with parameter values args (SQL
// literals), as one text.
func plan(t *testing.T, pool *pgxpool.Pool, sql string, args ...string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		// The connection goes back to the pool: leave no setting and no
		// statement of ours on it (DEALLOCATE ALL would also drop the
		// statements the pool's own cache expects to find).
		_, _ = conn.Exec(ctx, `DEALLOCATE checked_plan`)
		_, _ = conn.Exec(ctx, `RESET plan_cache_mode`)
	}()
	if _, err := conn.Exec(ctx, `PREPARE checked_plan AS `+sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("prepare: %v\n%s", err, sql)
	}
	rows, err := conn.Query(ctx, `EXPLAIN EXECUTE checked_plan(`+strings.Join(args, ", ")+`)`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return strings.Join(lines, "\n")
}

func TestTheTriggerChecksUseTheConversationIndexes(t *testing.T) {
	pool := newPool(t)
	seedConversationsAndGroups(t, pool, homeSchema)
	ctx := context.Background()

	checks := []struct {
		name  string
		sql   string
		args  []string
		index string
	}{
		{"overlap check of a schedule", pipelinetriggers.PreviousRunActiveSQLForTest(homeSchema),
			[]string{`'schedule-50'`}, "chat_message_group_streaming_idx"},
		{"run limit of an agent trigger", pipelinetriggers.AgentTriggerAdmissibleSQLForTest(homeSchema),
			[]string{`'trigger-50'`, `'1 hour'`, `'2 hours'`}, "chat_conversations_pipeline_trigger_idx"},
	}

	// BEFORE: drop the indexes, as a database that has not run 0286 has none.
	for _, name := range []string{
		"chat_conversations_pipeline_schedule_idx", "chat_conversations_pipeline_trigger_idx", "chat_message_group_streaming_idx",
	} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP INDEX %s.%s`, homeSchema, name)); err != nil {
			t.Fatalf("0286 did not create %s: %v", name, err)
		}
	}
	before := map[string]string{}
	for _, check := range checks {
		before[check.name] = plan(t, pool, check.sql, check.args...)
		if !strings.Contains(before[check.name], "Seq Scan on chat_conversations") &&
			!strings.Contains(before[check.name], "Seq Scan on chat_message_group") {
			t.Errorf("%s without the index: expected a sequential scan, got\n%s", check.name, before[check.name])
		}
	}
	webhookBefore := plan(t, pool, pipelinetriggers.WebhookRunCountsSQLForTest(homeSchema),
		`'trigger-50'`, `'1 hour'`, `'2 hours'`)

	// AFTER: the migration's own statements, which is also the second run of
	// the file: IF NOT EXISTS makes it a no-op when the indexes are there.
	migration := pipelinetriggers.TenantMigration0286ForTest(t)
	for run := 1; run <= 2; run++ {
		started := time.Now()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('search_path', $1, true)`, homeSchema); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, migration); err != nil {
			t.Fatalf("apply 0286 (run %d): %v", run, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("apply 0286, run %d, on 100,000 conversations: %s", run, time.Since(started))
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`ANALYZE %s.chat_conversations`, homeSchema)); err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		after := plan(t, pool, check.sql, check.args...)
		if !strings.Contains(after, check.index) {
			t.Errorf("%s does not use %s after 0286:\n%s", check.name, check.index, after)
		}
		t.Logf("%s\nBEFORE:\n%s\nAFTER:\n%s", check.name, before[check.name], after)
	}
	webhookAfter := plan(t, pool, pipelinetriggers.WebhookRunCountsSQLForTest(homeSchema),
		`'trigger-50'`, `'1 hour'`, `'2 hours'`)
	t.Logf("webhook run counts\nBEFORE:\n%s\nAFTER:\n%s", webhookBefore, webhookAfter)

	// A second run changed nothing: three indexes.
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND (indexname LIKE 'chat_conversations_pipeline_%' OR indexname = 'chat_message_group_streaming_idx')`, homeSchema).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("%d pipeline indexes after applying 0286 twice, want 3", n)
	}
}
