package migrations_test

// shared/0302 adds the ADR-0058 E1.1 event ids (issue 2342) to
// gateway.guardrail_verdicts and gateway.llm_request_logs. The ALTERs must be
// catalogue changes only: the runner applies every pending file in one
// transaction, so an index build or a validating CHECK would hold the
// gateway's hottest writer under the ALTER's lock for a full scan.

import (
	"os"
	"regexp"
	"testing"
)

const securitySignalEventIDMigration = "shared/0302_security_signal_event_ids.sql"

// Static, so it runs without a database.
func TestSecuritySignalEventIDMigrationBuildsNoIndexAndNoScan(t *testing.T) {
	body, err := os.ReadFile(securitySignalEventIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securitySignalEventIDMigration, err)
	}
	sql := stripSQLComments(string(body))
	if regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\b[^;]*\bON\s+gateway\.(llm_request_logs|guardrail_verdicts)\b`).MatchString(sql) {
		t.Fatal("0302 builds an index on a gateway request table inside the migration transaction")
	}
	if regexp.MustCompile(`(?i)\b(UNIQUE|PRIMARY\s+KEY|CHECK|NOT\s+NULL|DEFAULT|REFERENCES)\b`).MatchString(sql) {
		t.Fatal("0302 adds a constraint or a default; the new columns must be nullable with no default, no index and no CHECK")
	}
}

func TestSecuritySignalEventIDColumnsAreUnindexedNullableUUIDs(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()
	for _, tc := range []struct{ table, column string }{
		{"guardrail_verdicts", "event_id"},
		{"guardrail_verdicts", "request_event_id"},
		{"llm_request_logs", "event_id"},
	} {
		var dataType, nullable string
		var hasDefault bool
		if err := pool.QueryRow(ctx, `
SELECT data_type, is_nullable, column_default IS NOT NULL
  FROM information_schema.columns
 WHERE table_schema = 'gateway' AND table_name = $1 AND column_name = $2`, tc.table, tc.column).
			Scan(&dataType, &nullable, &hasDefault); err != nil {
			t.Fatalf("read gateway.%s.%s: %v", tc.table, tc.column, err)
		}
		if dataType != "uuid" || nullable != "YES" || hasDefault {
			t.Errorf("gateway.%s.%s = %s nullable=%s default=%v; want a nullable uuid with no default",
				tc.table, tc.column, dataType, nullable, hasDefault)
		}
		var indexed bool
		if err := pool.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM pg_index i
    JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
   WHERE i.indrelid = ('gateway.' || $1)::regclass AND a.attname = $2)`, tc.table, tc.column).Scan(&indexed); err != nil {
			t.Fatalf("probe index on gateway.%s.%s: %v", tc.table, tc.column, err)
		}
		if indexed {
			t.Errorf("0302 indexed gateway.%s.%s", tc.table, tc.column)
		}
	}
}
