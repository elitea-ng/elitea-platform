package migrations_test

// shared/0402 adds the client's session label (issue 4298) to
// gateway.llm_request_logs. It must be a catalogue change only, for the reason
// the 0365 test gives: the runner holds the ALTER's lock on the gateway's
// hottest writer until every pending file is applied.

import (
	"os"
	"regexp"
	"testing"
)

const gatewayRequestLogClientSessionMigration = "shared/0402_gateway_request_log_client_session.sql"

// Static, so it runs without a database.
func TestGatewayRequestLogClientSessionMigrationBuildsNoIndexAndNoScan(t *testing.T) {
	body, err := os.ReadFile(gatewayRequestLogClientSessionMigration)
	if err != nil {
		t.Fatalf("read %s: %v", gatewayRequestLogClientSessionMigration, err)
	}
	sql := stripSQLComments(string(body))
	if regexp.MustCompile(`(?i)\b(INDEX|UNIQUE|PRIMARY\s+KEY|CHECK|NOT\s+NULL|DEFAULT|REFERENCES)\b`).MatchString(sql) {
		t.Fatal("0402 adds an index, a constraint or a default; client_session must be a plain nullable column")
	}
	if !regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+gateway\.llm_request_logs\b`).MatchString(sql) {
		t.Fatal("0402 no longer alters gateway.llm_request_logs")
	}
	if !regexp.MustCompile(`(?is)set_config\('lock_timeout',\s*'10s',\s*true\).*ALTER\s+TABLE`).MatchString(sql) {
		t.Fatal("0402 must set a lock_timeout before the ALTER: a waiting ALTER stops the gateway's log writes")
	}
}

func TestGatewayRequestLogClientSessionIsANullableText(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := testContext()
	defer cancel()
	var dataType, nullable string
	var hasDefault bool
	if err := pool.QueryRow(ctx, `
SELECT data_type, is_nullable, column_default IS NOT NULL
  FROM information_schema.columns
 WHERE table_schema = 'gateway' AND table_name = 'llm_request_logs' AND column_name = 'client_session'`).
		Scan(&dataType, &nullable, &hasDefault); err != nil {
		t.Fatalf("read gateway.llm_request_logs.client_session: %v", err)
	}
	if dataType != "text" || nullable != "YES" || hasDefault {
		t.Errorf("client_session = %s nullable=%s default=%v; want a nullable text with no default", dataType, nullable, hasDefault)
	}
}
