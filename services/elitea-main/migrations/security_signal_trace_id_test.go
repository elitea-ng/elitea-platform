package migrations_test

// ADR-0058 E8.24 (issue 2696): shared/0323 adds the trace id column of the
// security signal ledger as a nullable column with NO default, backfills
// nothing and touches no trigger. A default or a NOT NULL would rewrite or
// refuse every existing row, and a backfill would invent ids for signals
// that never had a span. It needs no PostgreSQL: it reads the bytes the
// migration binary embeds.

import (
	"regexp"
	"strings"
	"testing"

	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const traceIDMigration = "shared/0323_security_signal_trace_id.sql"

// sqlStatements is the migration without its comments.
func sqlStatements(t *testing.T, path string) string {
	t.Helper()
	body, err := migrations.Files.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var b strings.Builder
	for _, line := range strings.Split(string(body), "\n") {
		if code, _, _ := strings.Cut(line, "--"); strings.TrimSpace(code) != "" {
			b.WriteString(code)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func TestSecuritySignalTraceIDColumnIsNullableWithNoDefault(t *testing.T) {
	t.Parallel()
	sql := sqlStatements(t, traceIDMigration)
	// COMMENT ON text is a string literal, not DDL: leave it out.
	ddl, _, _ := strings.Cut(sql, "COMMENT ON COLUMN")

	add := regexp.MustCompile(`(?is)ALTER\s+TABLE\s+elitea_runtime\.security_signals\s+ADD\s+COLUMN\s+IF\s+NOT\s+EXISTS\s+trace_id\s+text\b(.*?);`)
	m := add.FindStringSubmatch(ddl)
	if m == nil {
		t.Fatalf("%s does not add trace_id text to elitea_runtime.security_signals:\n%s", traceIDMigration, ddl)
	}
	column := strings.ToUpper(m[1])
	if strings.Contains(column, "DEFAULT") {
		t.Errorf("trace_id has a default: %s", m[1])
	}
	if strings.Contains(column, "NOT NULL") {
		t.Errorf("trace_id is NOT NULL: %s", m[1])
	}
	// The CHECK admits NULL and is added NOT VALID: validating it would
	// scan the whole ledger under the ALTER's exclusive lock.
	check := regexp.MustCompile(`(?is)ADD\s+CONSTRAINT\s+security_signals_trace_id_form\s+CHECK\s*\((.*?)\)\s*NOT\s+VALID\s*;`)
	c := check.FindStringSubmatch(ddl)
	if c == nil {
		t.Fatalf("%s does not add the trace_id CHECK as NOT VALID:\n%s", traceIDMigration, ddl)
	}
	if !strings.Contains(strings.ToUpper(c[1]), "TRACE_ID IS NULL OR") {
		t.Errorf("the CHECK of trace_id does not admit NULL: %s", c[1])
	}
	if strings.Contains(strings.ToUpper(ddl), "VALIDATE CONSTRAINT") {
		t.Error("the migration validates the CHECK, which scans the ledger")
	}

	upper := strings.ToUpper(ddl)
	for _, forbidden := range []string{"UPDATE ", "INSERT ", "CREATE INDEX", "CREATE TRIGGER", "CREATE OR REPLACE FUNCTION", "DROP ", "GRANT "} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("%s contains %q: the column is added and nothing else (no backfill, no index, no trigger change)", traceIDMigration, strings.TrimSpace(forbidden))
		}
	}
}
