package auditexport

// The sink identity mode against a real PostgreSQL built from the migration
// corpus (ADR-0058 E0.9a, issue 2336): shared 0328 adds identity_mode with
// the default identified for existing sink rows, the mode source reads it
// for the next batch, and the subject resolver gives one surrogate per user
// and creates none for a deleted account, and an erasure applies to the
// next batch. E0.9b (issue 2634): a mode change is audited, a change to
// identified raises platform.sink_changed in its transaction and a change to
// pseudonymous (a narrowing) raises nothing, and under a pseudonymous
// deployment default a change to identified without the re-identify
// permission or without a reason is refused and changes nothing.

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const identityMigration = "shared/0328_audit_export_sink_identity_mode.sql"

func TestIdentityModeMigrationDefaultsExistingSinksToIdentified(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	// Back to the shape before 0328, with sink rows that already exist.
	if _, err := pool.Exec(ctx, `
ALTER TABLE elitea_runtime.audit_export_sinks DROP COLUMN identity_mode, DROP COLUMN pseudonym_key_id;
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
VALUES ('otlp', 'otlp', 'operator', true, false), ('webhook', 'webhook', 'operator', true, true)
ON CONFLICT (name) DO NOTHING`); err != nil {
		t.Fatalf("undo 0328: %v", err)
	}
	body, err := fs.ReadFile(platformmigrations.Files, identityMigration)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply 0328: %v", err)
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
	var live objectids.UserID
	if err := pool.QueryRow(ctx,
		`INSERT INTO public.auth_core__user (email, name) VALUES ('live@example.test', 'live') RETURNING id`).Scan(&live); err != nil {
		t.Fatalf("create user: %v", err)
	}
	var deleted = objectids.UserIDFromTestNumber(424242424)
	subjects := NewPostgresSubjects(pool)
	first, err := subjects.Surrogates(ctx, []objectids.UserID{live, deleted})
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
	again, err := NewPostgresSubjects(pool).Surrogates(ctx, []objectids.UserID{live})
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
	after, err := subjects.Surrogates(ctx, []objectids.UserID{live})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after[live]; ok {
		t.Fatal("an erased person was still named by a surrogate")
	}
}

// allowPermissions holds the permissions of each user.
type allowPermissions map[objectids.UserID][]string

func (a allowPermissions) HasPermission(_ context.Context, userID objectids.UserID, permission string) (bool, error) {
	for _, p := range a[userID] {
		if p == permission {
			return true, nil
		}
	}
	return false, nil
}

// identitySink inserts a sink record and answers its id.
func identitySinkRecord(t *testing.T, pool *pgxpool.Pool, name, origin, mode string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, identity_mode)
VALUES ($1, 'webhook', $2, $3) RETURNING id::text`, name, origin, mode).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// identityUser creates an account and answers its id.
func identityUser(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return id
}

func storedMode(t *testing.T, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var mode string
	if err := pool.QueryRow(context.Background(),
		`SELECT identity_mode FROM elitea_runtime.audit_export_sinks WHERE id::text = $1`, id).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	return mode
}

func identityAuditEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
 WHERE event::text LIKE '%' || $1 || '%'`, ActionSinkIdentityModeChanged).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sinkChangedRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return len(signaltest.SignalsOf(t, pool, securitysignal.TypeSinkChanged))
}

func TestIdentityModeChangeIsAuditedAndRaisesSinkChanged(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	signaltest.Install(t)
	id := identitySinkRecord(t, pool, "admin_siem", SinkOriginAdministrator, IdentityIdentified)
	svc := mustIdentityService(t, IdentityService{DB: pool, AdminAudit: &recordingRecorder{}})
	admin := IdentityActor{UserID: identityUser(t, pool, "sink.admin@example.test")}

	got, err := svc.SetIdentityMode(ctx, id, IdentityPseudonymous, admin, "")
	if err != nil || got.Mode != IdentityPseudonymous {
		t.Fatalf("SetIdentityMode = %+v, %v", got, err)
	}
	if m := storedMode(t, pool, id); m != IdentityPseudonymous {
		t.Fatalf("stored mode %q", m)
	}
	if n := identityAuditEvents(t, pool); n != 1 {
		t.Fatalf("%d audit events of the change, want 1", n)
	}
	// A narrowing raises nothing.
	if n := sinkChangedRows(t, pool); n != 0 {
		t.Fatalf("%d platform.sink_changed rows for a change to pseudonymous, want 0", n)
	}
	// Setting the mode the sink has writes nothing.
	if _, err := svc.SetIdentityMode(ctx, id, IdentityPseudonymous, admin, ""); err != nil {
		t.Fatal(err)
	}
	if n := identityAuditEvents(t, pool); n != 1 {
		t.Fatalf("a no-op change wrote an audit event (%d)", n)
	}
	// Back to identified under the identified default: no permission needed.
	if got, err := svc.SetIdentityMode(ctx, id, IdentityIdentified, admin, ""); err != nil || got.Mode != IdentityIdentified {
		t.Fatalf("back to identified: %+v, %v", got, err)
	}
	if n := identityAuditEvents(t, pool); n != 2 {
		t.Fatalf("%d audit events after two changes, want 2", n)
	}
	signals := signaltest.SignalsOf(t, pool, securitysignal.TypeSinkChanged)
	if len(signals) != 1 {
		t.Fatalf("%d platform.sink_changed rows after the change to identified, want 1", len(signals))
	}
	if signals[0].Severity != securitysignal.SeverityHigh {
		t.Fatalf("platform.sink_changed severity %q, want high", signals[0].Severity)
	}
	if change, _ := signals[0].Label(securitysignal.LabelChange); change != SinkChangeIdentityIdentified {
		t.Fatalf("change label %q", change)
	}
}

func TestIdentifiedUnderAPseudonymousDefaultNeedsPermissionAndReason(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	signaltest.Install(t)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('security_signals', 'default_identity_mode', '"pseudonymous"'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`); err != nil {
		t.Fatal(err)
	}
	if mode, err := DeploymentDefaultIdentityMode(ctx, pool); err != nil || mode != IdentityPseudonymous {
		t.Fatalf("deployment default %q, %v", mode, err)
	}
	id := identitySinkRecord(t, pool, "admin_siem", SinkOriginAdministrator, IdentityPseudonymous)
	holder := identityUser(t, pool, "reidentify.holder@example.test")
	other := identityUser(t, pool, "no.permission@example.test")
	admin := &recordingRecorder{}
	svc := mustIdentityService(t, IdentityService{DB: pool, Permissions: allowPermissions{holder: {securitysignal.PermissionReidentify}}, AdminAudit: admin})

	refused := []struct {
		name   string
		actor  objectids.UserID
		reason string
		want   error
	}{
		{"without the permission", other, "incident 4711 needs the account", ErrReidentifyForbidden},
		{"without a reason", holder, "", ErrReidentifyNeedsReason},
		{"with a blank reason", holder, "   ", ErrReidentifyNeedsReason},
	}
	for _, c := range refused {
		if _, err := svc.SetIdentityMode(ctx, id, IdentityIdentified, IdentityActor{UserID: c.actor}, c.reason); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, want %v", c.name, err, c.want)
		}
		if m := storedMode(t, pool, id); m != IdentityPseudonymous {
			t.Fatalf("%s: the refused change set the mode to %q", c.name, m)
		}
		if n := identityAuditEvents(t, pool); n != 0 {
			t.Fatalf("%s: a refused change wrote %d audit events", c.name, n)
		}
		if n := sinkChangedRows(t, pool); n != 0 {
			t.Fatalf("%s: a refused change raised %d platform.sink_changed", c.name, n)
		}
	}

	got, err := svc.SetIdentityMode(ctx, id, IdentityIdentified, IdentityActor{UserID: holder}, "incident 4711 needs the account")
	if err != nil || got.Mode != IdentityIdentified {
		t.Fatalf("an allowed change: %+v, %v", got, err)
	}
	if n := identityAuditEvents(t, pool); n != 1 {
		t.Fatalf("%d audit events, want 1", n)
	}
	if n := sinkChangedRows(t, pool); n != 1 {
		t.Fatalf("%d platform.sink_changed rows, want 1", n)
	}
	// The admin audit row holds the reason; the refused attempts recorded none.
	if len(admin.events) != 1 || !strings.Contains(admin.events[0].Action, "incident 4711 needs the account") {
		t.Fatalf("admin audit rows %+v, want one with the reason", admin.events)
	}
}
