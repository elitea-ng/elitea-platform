package pipelinelimits_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

func TestCheckAdmitsValidDBNodesAndAllFourETLFixtures(t *testing.T) {
	t.Parallel()
	etlDir := filepath.Join("..", "..", "..", "..", "..", "scripts", "acceptance", "etl", "pipelines")
	for _, name := range []string{"bronze_ingest.yaml", "load_postgres.yaml", "load_mysql.yaml", "gold_build.yaml"} {
		raw, err := os.ReadFile(filepath.Join(etlDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := pipelinelimits.Check(string(raw)); err != nil {
			t.Fatalf("Check(%s) refused valid ETL pipeline: %v", name, err)
		}
		ops, err := pipelinelimits.DBNodeOperations(string(raw))
		if err != nil {
			t.Fatalf("DBNodeOperations(%s): %v", name, err)
		}
		if len(ops) == 0 {
			t.Fatalf("expected DB nodes in %s", name)
		}
		for _, op := range ops {
			dialect := "postgres"
			if strings.Contains(op.Operation, "mysql") {
				dialect = "mysql"
			}
			if err := pipelinelimits.ValidateDBNodeAgainstRule(op, dialect, op.Mode); err != nil {
				t.Fatalf("%s node %s failed dialect validation: %v", name, op.NodeID, err)
			}
		}
	}
}

func TestCheckRefusesInvalidDBNodesLimitsAndForbiddenFields(t *testing.T) {
	t.Parallel()
	for _, forbidden := range []string{
		"host: db.internal",
		"port: 5432",
		"username: admin",
		"password: secret",
		"connection_string: postgres://x",
		"configuration_id: 9",
		"dialect: postgres",
		"marker_table: elitea_effects",
	} {
		doc := "nodes:\n  - id: q1\n    type: db\n    operation: warehouse.read\n    " + forbidden + "\n    statements:\n      - sql: SELECT 1\n    output: [res]\n"
		err := pipelinelimits.Check(doc)
		if ref := pipelinelimits.Refusal(err); ref == nil || ref.Code != pipelinelimits.CodeDBNodeInvalid {
			t.Fatalf("expected CodeDBNodeInvalid for %q, got %v", forbidden, err)
		}
	}

	// Write statements 16 ok, 17 refused.
	makeWrite := func(n int) string {
		var b strings.Builder
		b.WriteString("nodes:\n  - id: w1\n    type: db\n    operation: warehouse.write\n    mode: write\n    statements:\n")
		for range n {
			b.WriteString("      - sql: INSERT INTO t VALUES (1)\n")
		}
		b.WriteString("    result: {mode: affected_counts}\n    output: [res]\n")
		return b.String()
	}
	if err := pipelinelimits.Check(makeWrite(16)); err != nil {
		t.Fatalf("16 write statements should pass: %v", err)
	}
	if err := pipelinelimits.Check(makeWrite(17)); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("17 write statements should be refused")
	}

	// Params 100 ok, 101 refused.
	makeParams := func(n int) string {
		var b strings.Builder
		b.WriteString("nodes:\n  - id: r1\n    type: db\n    operation: warehouse.read\n    statements:\n      - sql: SELECT 1\n        params:\n")
		for range n {
			b.WriteString("          - {from: k, type: text}\n")
		}
		b.WriteString("    output: [res]\n")
		return b.String()
	}
	if err := pipelinelimits.Check(makeParams(100)); err != nil {
		t.Fatalf("100 params should pass: %v", err)
	}
	if err := pipelinelimits.Check(makeParams(101)); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("101 params should be refused")
	}

	// DB settings timeout 120000 ok, 120001 refused with db_timeout_range.
	okTimeout := "nodes:\n  - id: r1\n    type: db\n    operation: warehouse.read\n    statements:\n      - sql: SELECT 1\n    output: [res]\n    settings: {timeout_ms: 120000}\n"
	if err := pipelinelimits.Check(okTimeout); err != nil {
		t.Fatalf("120000ms DB timeout should pass: %v", err)
	}
	overTimeout := "nodes:\n  - id: r1\n    type: db\n    operation: warehouse.read\n    statements:\n      - sql: SELECT 1\n    output: [res]\n    settings: {timeout_ms: 120001}\n"
	err := pipelinelimits.Check(overTimeout)
	if ref := pipelinelimits.Refusal(err); ref == nil || ref.Code != pipelinelimits.CodeNodeSettingsInvalid || !strings.Contains(ref.Message, "120000") {
		t.Fatalf("expected db_timeout_range refusal, got %v", err)
	}

	// Merge keys and duplicate keys refused.
	mergeDoc := "base: &b\n  operation: warehouse.read\nnodes:\n  - id: r1\n    type: db\n    <<: *b\n    statements:\n      - sql: SELECT 1\n    output: [res]\n"
	if err := pipelinelimits.Check(mergeDoc); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("merge keys on DB node must be refused")
	}
}

func TestDBNodesRefusedInsideParallelAndMapFanoutNaming5e4(t *testing.T) {
	t.Parallel()
	parallelDoc := `nodes:
  - id: p1
    type: parallel
    branches:
      - id: b1
        node: db_child
    output: [out]
  - id: db_child
    type: db
    operation: warehouse.read
    statements:
      - sql: SELECT 1
    output: [res]
`
	err := pipelinelimits.Check(parallelDoc)
	ref := pipelinelimits.Refusal(err)
	if ref == nil || ref.Code != pipelinelimits.CodeParallelBranchUnsupported || !strings.Contains(ref.Message, "db_child") || !strings.Contains(ref.Message, "5e-4") {
		t.Fatalf("expected Parallel DB refusal naming node and 5e-4, got %v", err)
	}

	mapDoc := `nodes:
  - id: m1
    type: map
    worker: db_worker
    source: items
    output: [out]
  - id: db_worker
    type: db
    operation: warehouse.read
    statements:
      - sql: SELECT 1
    output: [res]
`
	err = pipelinelimits.Check(mapDoc)
	ref = pipelinelimits.Refusal(err)
	if ref == nil || ref.Code != pipelinelimits.CodeMapFormUnsupported || !strings.Contains(ref.Message, "db_worker") || !strings.Contains(ref.Message, "5e-4") {
		t.Fatalf("expected Map DB refusal naming node and 5e-4, got %v", err)
	}
}

func TestValidateDBNodeAgainstRuleDialectAndReadOnly(t *testing.T) {
	t.Parallel()
	op := pipelinelimits.DBNodeOperation{
		NodeID:    "q1",
		Operation: "warehouse.read",
		Mode:      "read",
		Statements: []pipelinelimits.DBNodeStatement{
			{SQL: "SELECT '$2', $$ $3 $$ FROM t WHERE a = $1 AND b = $1 -- $9", ParamCount: 1},
		},
	}
	if err := pipelinelimits.ValidateDBNodeAgainstRule(op, "postgres", "read"); err != nil {
		t.Fatalf("valid PG read failed: %v", err)
	}
	if err := pipelinelimits.ValidateDBNodeAgainstRule(op, "mysql", "read"); err == nil {
		t.Fatalf("expected MySQL placeholder mismatch refusal")
	}

	// Write node on read rule refused.
	writeOp := pipelinelimits.DBNodeOperation{
		NodeID:     "w1",
		Operation:  "warehouse.read",
		Mode:       "write",
		Statements: []pipelinelimits.DBNodeStatement{{SQL: "INSERT INTO t VALUES ($1)", ParamCount: 1}},
	}
	if err := pipelinelimits.ValidateDBNodeAgainstRule(writeOp, "postgres", "read"); err == nil {
		t.Fatalf("expected write node on read rule to be refused")
	}

	// Read mode DML/DDL refused.
	dmlOp := pipelinelimits.DBNodeOperation{
		NodeID:     "q2",
		Operation:  "warehouse.read",
		Mode:       "read",
		Statements: []pipelinelimits.DBNodeStatement{{SQL: "UPDATE t SET x = $1", ParamCount: 1}},
	}
	if err := pipelinelimits.ValidateDBNodeAgainstRule(dmlOp, "postgres", "read"); err == nil {
		t.Fatalf("expected DML in read mode to be refused")
	}

	// SEC-04: write mode admits transactional DML (incl. PG ON CONFLICT DO UPDATE SET)
	// and refuses DDL, server/file/procedural commands, and quoting desync payloads.
	upsertOp := pipelinelimits.DBNodeOperation{
		NodeID:    "w_upsert",
		Operation: "warehouse.write",
		Mode:      "write",
		Statements: []pipelinelimits.DBNodeStatement{{
			SQL:        "INSERT INTO t(id, v) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v",
			ParamCount: 2,
		}},
	}
	if err := pipelinelimits.ValidateDBNodeAgainstRule(upsertOp, "postgres", "write"); err != nil {
		t.Fatalf("expected PG upsert in write mode to pass, got %v", err)
	}

	forbiddenWrites := []struct {
		name    string
		dialect string
		sql     string
	}{
		{"pg_copy_program", "postgres", "COPY t FROM PROGRAM 'id'"},
		{"pg_drop", "postgres", "DROP TABLE orders"},
		{"pg_truncate", "postgres", "TRUNCATE TABLE orders"},
		{"pg_create", "postgres", "CREATE TABLE x(id int)"},
		{"pg_alter", "postgres", "ALTER TABLE orders ADD COLUMN z int"},
		{"pg_grant", "postgres", "GRANT ALL ON orders TO public"},
		{"pg_do_block", "postgres", "DO $$ BEGIN PERFORM 1; END $$"},
		{"pg_call", "postgres", "CALL dangerous_proc()"},
		{"mysql_load_data", "mysql", "LOAD DATA INFILE '/etc/passwd' INTO TABLE t"},
		{"mysql_into_outfile", "mysql", "WITH cte AS (SELECT 1) SELECT * INTO OUTFILE '/tmp/x' FROM cte"},
		{"mysql_drop", "mysql", "DROP TABLE orders"},
		{"mysql_truncate", "mysql", "TRUNCATE TABLE orders"},
		{"mysql_call", "mysql", "CALL proc()"},
		{"mysql_backtick_desync", "mysql", "SELECT `a\\`; DROP TABLE x; -- ` FROM t"},
		{"pg_unicode_ident_desync", "postgres", `SELECT U&"a\" UESCAPE '!'; DROP TABLE x; -- "`},
		{"control_char_ff", "postgres", "SELECT\f1"},
	}
	for _, tc := range forbiddenWrites {
		mode := "write"
		if tc.name == "mysql_backtick_desync" || tc.name == "pg_unicode_ident_desync" || tc.name == "control_char_ff" {
			mode = "read"
		}
		op := pipelinelimits.DBNodeOperation{
			NodeID:     tc.name,
			Operation:  "warehouse.op",
			Mode:       mode,
			Statements: []pipelinelimits.DBNodeStatement{{SQL: tc.sql, ParamCount: 0}},
		}
		if err := pipelinelimits.ValidateDBNodeAgainstRule(op, tc.dialect, "write"); err == nil {
			t.Fatalf("case %s: expected refusal for %q", tc.name, tc.sql)
		}
	}
}

func TestDBNodeRefusesExplicitNullFieldsAndArtifactMode(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "mode_null",
			yaml: "state:\n  out: {type: dict}\nentry_point: q\nnodes:\n  - id: q\n    type: db\n    operation: wh.read\n    mode: null\n    statements:\n      - sql: \"SELECT 1\"\n    output: [out]\n    transition: END\n",
		},
		{
			name: "input_null",
			yaml: "state:\n  out: {type: dict}\nentry_point: q\nnodes:\n  - id: q\n    type: db\n    operation: wh.read\n    input: null\n    statements:\n      - sql: \"SELECT 1\"\n    output: [out]\n    transition: END\n",
		},
		{
			name: "params_null",
			yaml: "state:\n  out: {type: dict}\nentry_point: q\nnodes:\n  - id: q\n    type: db\n    operation: wh.read\n    statements:\n      - sql: \"SELECT 1\"\n        params: null\n    output: [out]\n    transition: END\n",
		},
		{
			name: "result_artifact_deferred",
			yaml: "state:\n  out: {type: dict}\nentry_point: q\nnodes:\n  - id: q\n    type: db\n    operation: wh.read\n    statements:\n      - sql: \"SELECT 1\"\n    result:\n      mode: artifact\n    output: [out]\n    transition: END\n",
		},
	}
	for _, tc := range cases {
		if err := pipelinelimits.Check(tc.yaml); err == nil {
			t.Fatalf("case %s: expected pipelinelimits.Check refusal", tc.name)
		}
	}
}
