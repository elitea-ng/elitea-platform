package auditexport

// The sink identity mode against a real PostgreSQL built from the migration
// corpus (ADR-0058 E0.9a, issue 2336): shared 0319 adds identity_mode with
// the default identified for existing sink rows, the mode source reads it
// for the next batch, and the subject resolver gives one surrogate per user
// and creates none for a deleted account, and an erasure applies to the
// next batch.

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const identityMigration = "shared/0319_audit_export_sink_identity_mode.sql"

func TestIdentityModeMigrationDefaultsExistingSinksToIdentified(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	// Back to the shape before 0319, with sink rows that already exist.
	if _, err := pool.Exec(ctx, `
ALTER TABLE elitea_runtime.audit_export_sinks DROP COLUMN identity_mode, DROP COLUMN pseudonym_key_id;
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
VALUES ('otlp', 'otlp', 'operator', true, false), ('webhook', 'webhook', 'operator', true, true)
ON CONFLICT (name) DO NOTHING`); err != nil {
		t.Fatalf("undo 0319: %v", err)
	}
	body, err := fs.ReadFile(platformmigrations.Files, identityMigration)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply 0319: %v", err)
		}
	}
	rows, err := pool.Query(ctx, `SELECT name, identity_mode, pseudonym_key_id FROM elitea_runtime.audit_export_sinks ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var (
			name, mode string
			keyID      *string
		)
		if err := rows.Scan(&name, &mode, &keyID); err != nil {
			t.Fatal(err)
		}
		n++
		if mode != IdentityIdentified || keyID != nil {
			t.Errorf("sink %s: mode %q key %v, want identified and no key id", name, mode, keyID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("%d sink rows, want the two existing ones", n)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET identity_mode = 'anonymous' WHERE name = 'otlp'`); err == nil {
		t.Error("identity_mode accepted a value outside the closed set")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET pseudonym_key_id = 'bad id!' WHERE name = 'otlp'`); err == nil {
		t.Error("pseudonym_key_id accepted a value outside the key id grammar")
	}
}

func TestModeSourceReadsTheRecordForTheNextBatch(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('webhook', 'webhook', 'operator')
ON CONFLICT (name) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	modes := &PostgresModeSource{DB: pool, TTL: time.Second, Now: func() time.Time { return now }}
	got, err := modes.SinkIdentity(ctx, "webhook")
	if err != nil || got.Mode != IdentityIdentified {
		t.Fatalf("SinkIdentity = %+v, %v", got, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET identity_mode = 'pseudonymous', pseudonym_key_id = 'k2' WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}
	if got, _ := modes.SinkIdentity(ctx, "webhook"); got.Mode != IdentityIdentified {
		t.Fatalf("inside the cache window: %+v", got)
	}
	now = now.Add(2 * time.Second)
	got, err = modes.SinkIdentity(ctx, "webhook")
	if err != nil || got.Mode != IdentityPseudonymous || got.KeyID != "k2" {
		t.Fatalf("after the cache window: %+v, %v", got, err)
	}
	if got, err := modes.SinkIdentity(ctx, "no_record"); err != nil || got.Mode != IdentityIdentified {
		t.Fatalf("a sink with no record: %+v, %v", got, err)
	}
	// A record of another origin is the sink's record too: a pseudonymous
	// administrator sink is never read as "no record" (identified).
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, identity_mode, pseudonym_key_id)
VALUES ('admin_siem', 'webhook', 'administrator', 'pseudonymous', 'k3')`); err != nil {
		t.Fatal(err)
	}
	if got, err := modes.SinkIdentity(ctx, "admin_siem"); err != nil || got.Mode != IdentityPseudonymous || got.KeyID != "k3" {
		t.Fatalf("an administrator sink: %+v, %v", got, err)
	}
}

func TestSubjectResolverGivesOneSurrogateAndNoneForADeletedAccount(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	var live int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO public.auth_core__user (email, name) VALUES ('live@example.test', 'live') RETURNING id`).Scan(&live); err != nil {
		t.Fatalf("create user: %v", err)
	}
	const deleted = int64(424242424)
	subjects := NewPostgresSubjects(pool)
	first, err := subjects.Surrogates(ctx, []int64{live, deleted})
	if err != nil {
		t.Fatal(err)
	}
	if first[live] == "" {
		t.Fatal("no surrogate for a living account")
	}
	if _, ok := first[deleted]; ok {
		t.Fatal("a surrogate was issued for an account that does not exist")
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, deleted).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("%d mapping rows for a deleted account", rows)
	}
	// A fresh resolver (another replica) reads the same surrogate.
	again, err := NewPostgresSubjects(pool).Surrogates(ctx, []int64{live})
	if err != nil || again[live] != first[live] {
		t.Fatalf("second read %q, %v; want %q", again[live], err, first[live])
	}
	// An erasure applies to the next batch of the same resolver: no cache
	// keeps naming the erased person by their pseudonym.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := securitysignal.Delete(ctx, tx, live); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, live)
		return err
	}); err != nil {
		t.Fatalf("erase: %v", err)
	}
	after, err := subjects.Surrogates(ctx, []int64{live})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after[live]; ok {
		t.Fatal("an erased person was still named by a surrogate")
	}
}
