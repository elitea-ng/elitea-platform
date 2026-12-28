package admin_test

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// securityAuditOutboxMigration is the security audit outbox the role write
// paths append their admin.access.changed events to (ADR-0059 R1.5). A role
// write fails closed without it, so every fixture that writes roles applies
// the real migration.
const securityAuditOutboxMigration = "shared/0183_security_audit_outbox.sql"

// securityAuditGUIDMigration is the migration of the switch to GUIDs (ADR-0068).
// Its first statement widens the partition key of the outbox to a GUID and adds
// the head column closed_to that the appender reads; the rest of the file works
// on tables these fixtures do not build. The fixture applies that statement
// only, the one a deployment's outbox needs to take the event of a GUID project.
const securityAuditGUIDMigration = "shared/0432_audit_guid_chains.sql"

func applySecurityAuditOutbox(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	body, err := fs.ReadFile(migrations.Files, securityAuditOutboxMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securityAuditOutboxMigration, err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply %s: %v", securityAuditOutboxMigration, err)
	}
	guid, err := fs.ReadFile(migrations.Files, securityAuditGUIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securityAuditGUIDMigration, err)
	}
	text := string(guid)
	start := strings.Index(text, "DO $$\nDECLARE\n    t       text;")
	if start < 0 {
		t.Fatalf("%s has no partition key statement", securityAuditGUIDMigration)
	}
	end := strings.Index(text[start:], "\n$$;")
	if end < 0 {
		t.Fatalf("%s: the partition key statement does not end", securityAuditGUIDMigration)
	}
	if _, err := pool.Exec(ctx, text[start:start+end+len("\n$$;")]); err != nil {
		t.Fatalf("apply the partition key statement of %s: %v", securityAuditGUIDMigration, err)
	}
}

// securityLedgerGUIDMigration is the migration of the switch for the signal
// ledger (ADR-0068): it adds the head column closed_to that a signal append
// locks, and the GUID columns; the table of closures it reads is in the tail of
// the audit migration. signaltest.ApplyLedger applies the ledger as it
// was before the switch.
const securityLedgerGUIDMigration = "shared/0433_ledger_guid_chains.sql"

// applySignalLedger builds the signal ledger of a deployment after the switch
// in the fixture database.
func applySignalLedger(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	signaltest.ApplyLedger(t, pool)
	// The ledger's own table of closures is made by the tail of the audit
	// migration, after its statements on the audit tables.
	audit, err := fs.ReadFile(migrations.Files, securityAuditGUIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securityAuditGUIDMigration, err)
	}
	const ledgerPart = "-- ── The ledger of security signals: the position at the switch"
	text := string(audit)
	start := strings.Index(text, ledgerPart)
	if start < 0 {
		t.Fatalf("%s has no ledger part", securityAuditGUIDMigration)
	}
	if _, err := pool.Exec(context.Background(), text[start:]); err != nil {
		t.Fatalf("apply the ledger part of %s: %v", securityAuditGUIDMigration, err)
	}
	body, err := fs.ReadFile(migrations.Files, securityLedgerGUIDMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securityLedgerGUIDMigration, err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", securityLedgerGUIDMigration, err)
	}
}
