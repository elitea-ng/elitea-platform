package migrations_test

// Shared 0398 (issue 3806, ADR-0064 F.3): chain form v4 of
// centry.audit_events. The database is put back where it stood before 0398
// (the chain forms of 0276 and 0336 and no agentic column), rows are chained
// in v2 and v3, 0398 is applied, and rows are chained in v4:
//
//   - every row written before the migration verifies unchanged, and its
//     canonical text is the same before and after;
//   - the cut-over is exactly one position: the head's next;
//   - the append-only trigger refuses a change of a field form 4 hashes, and
//     lets a change of a column a v3 row never hashed through;
//   - a second apply changes nothing.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

const (
	auditChain0206     = "shared/0206_audit_events_chain.sql"
	auditChain0276     = "shared/0276_audit_events_chain_form_v2.sql"
	auditChain0336     = "shared/0336_audit_events_chain_form_v3.sql"
	auditChainFormV4   = "shared/0399_audit_events_chain_form_v4.sql"
	auditV4ColumnsList = "via, mcp_client, tool, plan_id, approval_id, critical_apply, conversation_id, turn_id"
)

// auditChainBeforeV4 is a database where 0398 has not run: the forms of 0276
// and 0336 recorded afresh, and none of the agentic columns.
func auditChainBeforeV4(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newMigratedPool(t)
	ctx := context.Background()
	execMigrationFile(t, pool, auditChain0206)
	for _, statement := range []string{
		`DROP TABLE elitea_runtime.audit_events_chain_forms`,
		`DROP FUNCTION centry.audit_event_canonical_v4(centry.audit_events, text, bigint)`,
		`DROP FUNCTION centry.audit_event_canonical_v3(centry.audit_events, text, bigint)`,
		`DROP FUNCTION centry.audit_event_canonical_v2(centry.audit_events, text, bigint)`,
		`DROP FUNCTION centry.audit_event_canonical_v1(centry.audit_events, text, bigint)`,
		`ALTER TABLE centry.audit_events DROP CONSTRAINT audit_events_via_check, DROP CONSTRAINT audit_events_critical_apply_check`,
		`ALTER TABLE centry.audit_events DROP COLUMN via, DROP COLUMN mcp_client, DROP COLUMN tool, DROP COLUMN plan_id,
         DROP COLUMN approval_id, DROP COLUMN critical_apply, DROP COLUMN conversation_id, DROP COLUMN turn_id`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	execMigrationFile(t, pool, auditChain0276)
	execMigrationFile(t, pool, auditChain0336)
	return pool
}

func insertChainedRow(t *testing.T, pool *pgxpool.Pool, action, extraColumns, extraValues string) int64 {
	t.Helper()
	var id int64
	statement := `INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error` + extraColumns + `)
VALUES ($1, 'api', $2, 1.5, false` + extraValues + `) RETURNING id`
	if err := pool.QueryRow(context.Background(), statement, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), action).Scan(&id); err != nil {
		t.Fatalf("insert %q: %v", action, err)
	}
	return id
}

func canonicalAt(t *testing.T, pool *pgxpool.Pool, seq int64) string {
	t.Helper()
	var canonical string
	queryRow(t, pool, `
SELECT centry.audit_event_canonical(e, l.partition_key, l.partition_seq)
  FROM elitea_runtime.audit_events_chain l JOIN centry.audit_events e ON e.id = l.audit_id
 WHERE l.partition_key = '0' AND l.partition_seq = `+strconv.FormatInt(seq, 10), &canonical)
	return canonical
}

func verifyAuditChain(t *testing.T, pool *pgxpool.Pool) audit.ChainReport {
	t.Helper()
	report, err := audit.VerifyChain(context.Background(), pool, 0, 0)
	if err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
	return report
}

func TestAuditChainFormV4CutsOverAtOnePositionAndEarlierRowsVerify(t *testing.T) {
	pool := auditChainBeforeV4(t)
	ctx := context.Background()

	// Rows chained before 0398: position 1 in v2, 2 and 3 in v3.
	for _, action := range []string{"PUT /before/1", "PUT /before/2", "PUT /before/3"} {
		insertChainedRow(t, pool, action, "", "")
	}
	if report := verifyAuditChain(t, pool); report.Break != nil || report.Checked != 3 || report.HeadSeq != 3 {
		t.Fatalf("chain before 0398: %+v (break %+v)", report, report.Break)
	}
	before := []string{canonicalAt(t, pool, 1), canonicalAt(t, pool, 2), canonicalAt(t, pool, 3)}
	if !strings.HasPrefix(before[0], `["elitea.audit_events.v2"`) || !strings.HasPrefix(before[2], `["elitea.audit_events.v3"`) {
		t.Fatalf("forms before 0398: %s / %s", before[0], before[2])
	}

	// 0398, twice: it is idempotent.
	execMigrationFile(t, pool, auditChainFormV4)
	execMigrationFile(t, pool, auditChainFormV4)
	var from, forms int64
	queryRow(t, pool, `SELECT from_seq FROM elitea_runtime.audit_events_chain_forms WHERE partition_key = '0' AND form_version = 4`, &from)
	queryRow(t, pool, `SELECT count(*) FROM elitea_runtime.audit_events_chain_forms WHERE partition_key = '0'`, &forms)
	if from != 4 || forms != 3 {
		t.Fatalf("form v4 cut-over at %d with %d forms, want position 4 (the head's next) and forms 2, 3 and 4", from, forms)
	}
	for seq, want := range before {
		if got := canonicalAt(t, pool, int64(seq+1)); got != want {
			t.Fatalf("0398 changed the canonical text of position %d:\n%s\n%s", seq+1, want, got)
		}
	}
	if report := verifyAuditChain(t, pool); report.Break != nil || report.Checked != 3 {
		t.Fatalf("chain after 0398: %+v (break %+v)", report, report.Break)
	}

	// Rows chained after: position 4 is an agent's step, position 5 is not.
	agentID := insertChainedRow(t, pool, "PUT /agent", `, via, mcp_client, tool, plan_id, approval_id, critical_apply, conversation_id, turn_id`,
		`, 'mcp', 'Example Client', 'apply_plan', 'plan-1', 'approval-1', 'client', 'conversation-1', 'turn-1'`)
	insertChainedRow(t, pool, "PUT /after", "", "")
	if c := canonicalAt(t, pool, 4); !strings.HasPrefix(c, `["elitea.audit_events.v4"`) ||
		!strings.HasSuffix(c, `, "mcp", "Example Client", "apply_plan", "plan-1", "approval-1", "client", "conversation-1", "turn-1"]`) {
		t.Fatalf("position 4 canonical = %s, want v4 ending with the eight agentic fields", c)
	}
	if c := canonicalAt(t, pool, 5); !strings.HasPrefix(c, `["elitea.audit_events.v4"`) || !strings.HasSuffix(c, `, null, null, null, null, null, null, null, null]`) {
		t.Fatalf("position 5 canonical = %s, want v4 with the eight fields null", c)
	}
	report := verifyAuditChain(t, pool)
	if report.Break != nil || report.Checked != 5 || report.HeadSeq != 5 {
		t.Fatalf("chain across the v3 to v4 boundary: %+v (break %+v)", report, report.Break)
	}
	if first, err := audit.VerifyChain(ctx, pool, 4, 0); err != nil || first.Break != nil || first.Checked != 2 {
		t.Fatalf("from the cut-over: %+v, %v", first, err)
	}

	// The append-only trigger refuses a change of every field form 4 hashes.
	for _, set := range []string{"via = 'assistant'", "mcp_client = 'Other'", "tool = 'other'", "plan_id = 'plan-2'",
		"approval_id = NULL", "critical_apply = 'console'", "conversation_id = 'conversation-2'", "turn_id = 'turn-2'"} {
		if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET `+set+` WHERE id = `+strconv.FormatInt(agentID, 10)); err == nil ||
			!strings.Contains(err.Error(), "append-only") {
			t.Fatalf("UPDATE %s of a v4 row: err = %v, want the append-only refusal", set, err)
		}
	}
	// A row chained before the cut-over never hashed the new columns: the
	// trigger lets a change of them through, and the chain still verifies.
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET tool = 'later' WHERE id = (
SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = 3)`); err != nil {
		t.Fatalf("a v3 row's agentic column is outside its hash: %v", err)
	}
	if report := verifyAuditChain(t, pool); report.Break != nil || report.Checked != 5 {
		t.Fatalf("chain after changing a v3 row's tool: %+v (break %+v)", report, report.Break)
	}

	// Past the guard (owner rights) a change of a v4 field breaks the chain at
	// that row.
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET tool = 'forged' WHERE id = `+strconv.FormatInt(agentID, 10)+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	tampered := verifyAuditChain(t, pool)
	if tampered.Break == nil || tampered.Break.PartitionSeq != 4 || !strings.Contains(tampered.Break.Reason, "hash does not match") {
		t.Fatalf("tampered v4 row: report %+v, break %+v", tampered, tampered.Break)
	}
}

// The values the columns accept are closed where the ADR closes them, and a
// column added by 0398 is nullable and absent from nothing else's way.
func TestAuditEventsAgenticColumnsAreNullableAndChecked(t *testing.T) {
	pool := newMigratedPool(t)
	ctx := context.Background()
	for column, bad := range map[string]string{"via": "robot", "critical_apply": "elsewhere"} {
		if _, err := pool.Exec(ctx, `INSERT INTO centry.audit_events (event_type, action, `+column+`) VALUES ('api', 'x', '`+bad+`')`); err == nil {
			t.Errorf("%s = %q was accepted", column, bad)
		}
	}
	var nullable int
	queryRow(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'centry' AND table_name = 'audit_events'
   AND is_nullable = 'YES' AND column_name = ANY (string_to_array('`+strings.ReplaceAll(auditV4ColumnsList, " ", "")+`', ','))`, &nullable)
	if nullable != 8 {
		t.Fatalf("%d of the eight agentic columns are nullable, want 8", nullable)
	}
}
