package migrations_test

// shared/0365 adds the ADR-0058 E8.12 trace id (issue 2448) to
// gateway.llm_request_logs. The ALTER must be a catalogue change only: the
// runner applies every pending file in one transaction, so an index build, a
// default or a validating CHECK would hold the gateway's hottest writer under
// the ALTER's lock, and a NOT NULL would refuse the rows of a gateway that
// has no trace id to give.

import (
	"os"
	"regexp"
	"testing"
)

const gatewayRequestLogTraceIDMigration = "shared/0365_gateway_request_log_trace_id.sql"

// Static, so it runs without a database.
func TestGatewayRequestLogTraceIDMigrationBuildsNoIndexAndNoScan(t *testing.T) {
	body, err := os.ReadFile(gatewayRequestLogTraceIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", gatewayRequestLogTraceIDMigration, err)
	}
	sql := stripSQLComments(string(body))
	if regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\b`).MatchString(sql) {
		t.Fatal("0365 builds an index inside the migration transaction")
	}
	if regexp.MustCompile(`(?i)\b(UNIQUE|PRIMARY\s+KEY|CHECK|NOT\s+NULL|DEFAULT|REFERENCES)\b`).MatchString(sql) {
		t.Fatal("0365 adds a constraint or a default; trace_id must be nullable with no default, no index and no CHECK")
	}
	if !regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+gateway\.llm_request_logs\b`).MatchString(sql) {
		t.Fatal("0365 no longer alters gateway.llm_request_logs")
	}
}

// The database probe: the column exists, is nullable with no default, and no
// index covers it.
func TestGatewayRequestLogTraceIDIsAnUnindexedNullableText(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()
	var dataType, nullable string
	var hasDefault bool
	if err := pool.QueryRow(ctx, `
SELECT data_type, is_nullable, column_default IS NOT NULL
  FROM information_schema.columns
 WHERE table_schema = 'gateway' AND table_name = 'llm_request_logs' AND column_name = 'trace_id'`).
		Scan(&dataType, &nullable, &hasDefault); err != nil {
		t.Fatalf("read gateway.llm_request_logs.trace_id: %v", err)
	}
	if dataType != "text" || nullable != "YES" || hasDefault {
		t.Errorf("gateway.llm_request_logs.trace_id = %s nullable=%s default=%v; want a nullable text with no default",
			dataType, nullable, hasDefault)
	}
	var indexed bool
	if err := pool.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM pg_index i
    JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
   WHERE i.indrelid = 'gateway.llm_request_logs'::regclass AND a.attname = 'trace_id')`).Scan(&indexed); err != nil {
		t.Fatalf("probe index on gateway.llm_request_logs.trace_id: %v", err)
	}
	if indexed {
		t.Error("0365 indexed gateway.llm_request_logs.trace_id")
	}
	var checks int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM pg_constraint c
  JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
 WHERE c.conrelid = 'gateway.llm_request_logs'::regclass AND a.attname = 'trace_id'`).Scan(&checks); err != nil {
		t.Fatalf("probe constraints on gateway.llm_request_logs.trace_id: %v", err)
	}
	if checks != 0 {
		t.Errorf("gateway.llm_request_logs.trace_id carries %d constraint(s); want none", checks)
	}
}
