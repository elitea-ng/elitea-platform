package migrations_test

// shared/0307 gives the gateway the table where each replica writes its
// count of security signals never published, by type (ADR-0058 E1.10c,
// issue 2651). It creates that table and nothing else: no index on any
// other table (an index build on gateway.llm_request_logs or
// gateway.guardrail_verdicts would hold the gateway's hottest writers under
// the migration transaction's lock), and the new table has its primary key
// only.

import (
	"os"
	"regexp"
	"testing"
)

const gatewayPublishFailuresMigration = "shared/0307_gateway_signal_publish_failures.sql"

// Static, so it runs without a database.
func TestGatewayPublishFailuresMigrationCreatesOnlyTheNewTable(t *testing.T) {
	body, err := os.ReadFile(gatewayPublishFailuresMigration)
	if err != nil {
		t.Fatalf("read %s: %v", gatewayPublishFailuresMigration, err)
	}
	sql := stripSQLComments(string(body))
	if regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\b`).MatchString(sql) {
		t.Fatal("0307 builds an index; the table needs its primary key only")
	}
	if regexp.MustCompile(`(?i)\b(ALTER|DROP|UPDATE|DELETE|INSERT)\b`).MatchString(sql) {
		t.Fatal("0307 changes an existing object or data; it may only create the new table")
	}
	creates := regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+([a-z_.]+)`).FindAllStringSubmatch(sql, -1)
	if len(creates) != 1 || creates[0][1] != "gateway.security_signal_publish_failures" {
		t.Fatalf("0307 creates %v; want gateway.security_signal_publish_failures only", creates)
	}
}

func TestGatewayPublishFailuresTableHasItsPrimaryKeyOnly(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()
	rows, err := pool.Query(ctx, `SELECT indexrelid::regclass::text, indisprimary FROM pg_index
		WHERE indrelid = 'gateway.security_signal_publish_failures'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		var primary bool
		if err := rows.Scan(&name, &primary); err != nil {
			t.Fatal(err)
		}
		if !primary {
			t.Errorf("index %s on the publish failure table is not its primary key", name)
		}
		n++
	}
	if n != 1 {
		t.Fatalf("%d indexes on the publish failure table, want the primary key only", n)
	}
}
