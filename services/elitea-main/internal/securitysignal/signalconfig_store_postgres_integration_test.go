package securitysignal_test

// The project severity override store (shared 0303, ADR-0058 decision 8,
// issue 2337) against a real migrated database: a row round-trips, a value
// below the platform's is refused at write time, each change is one
// config.changed event in the write's transaction, and a project holds at
// most MaxSeverityOverrides rows. CI-only: skipped without the integration
// database.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// newSecuritySignalSettingsPool is a migrated database with the platform
// section table, which the bootstrap schema (not the ledgered corpus) owns.
func newSecuritySignalSettingsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := securitysignal.LedgerPoolForTest(t)
	if _, err := pool.Exec(t.Context(), `
CREATE SCHEMA IF NOT EXISTS centry;
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL,
    key VARCHAR(128) NOT NULL,
    value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(),
    updated_by VARCHAR(255),
    PRIMARY KEY (section, key)
)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func setProjectOverride(t *testing.T, pool *pgxpool.Pool, projectID int64, entry string) error {
	t.Helper()
	o, err := signalconfig.ParseSeverityOverride(entry)
	if err != nil {
		t.Fatal(err)
	}
	return pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return signalconfig.SetSecuritySignalProjectOverrideTx(t.Context(), tx, nil, objectids.V4FromTestNumber[objectids.ProjectID](uint64(projectID)), o, objectids.UserIDFromTestNumber(7))
	})
}

func projectOverrideEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT (event->'data'->>'action') || ' ' ||
       array_to_string(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'reasons')), ',')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed'
  AND event->'data'->>'action' LIKE 'config.security_signals.%'
ORDER BY seq`)
	if err != nil {
		t.Fatalf("read the audit events: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSecuritySignalProjectOverridesRoundTripAndOnlyRaise(t *testing.T) {
	pool := newSecuritySignalSettingsPool(t)
	ctx := t.Context()

	if err := setProjectOverride(t, pool, 31, "access.authz_denied=high"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := setProjectOverride(t, pool, 31, "access.escalation_refused:rejected:role_self_escalation=critical"); err != nil {
		t.Fatalf("set one row: %v", err)
	}
	// The same row again updates it.
	if err := setProjectOverride(t, pool, 31, "access.authz_denied=medium"); err != nil {
		t.Fatalf("update: %v", err)
	}
	var got []string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := signalconfig.ListSecuritySignalProjectOverridesTx(ctx, tx, objectids.V4FromTestNumber[objectids.ProjectID](31))
		for _, r := range rows {
			got = append(got, fmt.Sprintf("%s %s by %s", r.ProjectID, r.SeverityOverride, r.UpdatedBy))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		objectids.V4FromTestNumber[objectids.ProjectID](31).String() + " access.authz_denied=medium by 00000000-0000-0000-0000-000000000007",
		objectids.V4FromTestNumber[objectids.ProjectID](31).String() + " access.escalation_refused:rejected:role_self_escalation=critical by 00000000-0000-0000-0000-000000000007",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	all, err := signalconfig.ListSecuritySignalProjectOverridesVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return pool.Query(ctx, sql, args...)
	})
	if err != nil || len(all) != 2 {
		t.Fatalf("every row = %v, %v", all, err)
	}

	// The platform raises access.authz_denied to high: a project value
	// below it is refused at write time, equal and higher are accepted.
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ('security_signals', 'severity_overrides', '["access.authz_denied=high"]'::jsonb, (now() AT TIME ZONE 'UTC'), 'op')`); err != nil {
		t.Fatal(err)
	}
	err = setProjectOverride(t, pool, 31, "access.authz_denied=medium")
	if !errors.Is(err, signalconfig.ErrSecuritySignalProjectOverride) || !strings.Contains(err.Error(), "can only raise") {
		t.Fatalf("below the platform: err = %v", err)
	}
	for _, entry := range []string{"access.authz_denied=high", "access.authz_denied:rejected=critical"} {
		if err := setProjectOverride(t, pool, 31, entry); err != nil {
			t.Fatalf("%s: %v", entry, err)
		}
	}
	// An unknown type or row is refused, naming the rows.
	if err := setProjectOverride(t, pool, 31, "access.authz_denied:blocked=critical"); err == nil ||
		!strings.Contains(err.Error(), "its rows are rejected") {
		t.Fatalf("unknown row: err = %v", err)
	}

	deleted, err := func() (bool, error) {
		var ok bool
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			ok, err = signalconfig.DeleteSecuritySignalProjectOverrideTx(ctx, tx, objectids.V4FromTestNumber[objectids.ProjectID](31), "access.authz_denied", "rejected", objectids.UserIDFromTestNumber(7))
			return err
		})
		return ok, err
	}()
	if err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}

	events := projectOverrideEvents(t, pool)
	wantEvents := []string{
		"config.security_signals.project_override.set type:access.authz_denied,row:all,severity:high",
		"config.security_signals.project_override.set type:access.escalation_refused,row:rejected:role_self_escalation,severity:critical",
		// high to medium lowers the project's effective severity (E0.15a).
		"config.security_signals.project_override.set type:access.authz_denied,row:all,severity:medium,control_disabled:severity_lowered",
		"config.security_signals.project_override.set type:access.authz_denied,row:all,severity:high",
		"config.security_signals.project_override.set type:access.authz_denied,row:rejected,severity:critical",
		// Removing the critical row lowers it back to the platform value.
		"config.security_signals.project_override.deleted type:access.authz_denied,row:rejected,control_disabled:severity_lowered",
	}
	if strings.Join(events, "\n") != strings.Join(wantEvents, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(events, "\n"), strings.Join(wantEvents, "\n"))
	}
}

func TestSecuritySignalProjectOverridesAreCapped(t *testing.T) {
	pool := newSecuritySignalSettingsPool(t)
	if _, err := pool.Exec(t.Context(), `
INSERT INTO elitea_runtime.security_signal_project_settings (project_id, signal_type, row_key, severity, updated_by)
SELECT $2::uuid, 'access.fixture_' || n, '', 'high', '00000000-0000-0000-0000-000000000007' FROM generate_series(1, $1) AS n`, signalconfig.MaxSeverityOverrides, objectids.V4FromTestNumber[objectids.ProjectID](32)); err != nil {
		t.Fatal(err)
	}
	if err := setProjectOverride(t, pool, 32, "access.authz_denied=high"); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("past the cap: err = %v", err)
	}
	// Another project is not affected.
	if err := setProjectOverride(t, pool, 33, "access.authz_denied=high"); err != nil {
		t.Fatal(err)
	}
}

func sinkChangedRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(),
		`SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = 'platform.sink_changed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// AC (E7.4, #2432): a save of the security_signals section that switches
// the export to full addresses is one config.changed event and raises one
// platform.sink_changed, in the save's transaction; switching back is a
// config.changed event and raises nothing.
func TestSavingFullAddressesRaisesSinkChanged(t *testing.T) {
	pool := newSecuritySignalSettingsPool(t)
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest()})
	t.Cleanup(securitysignal.InstallAuditSignals(ingester))

	save := func(prior platformconfig.Values, value string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			return signalconfig.RecordSecuritySignalsConfigChangeTx(t.Context(), tx, prior,
				map[string]any{signalconfig.KeySecuritySignalsAddressTruncation: value}, "00000000-0000-0000-0000-000000000007")
		}); err != nil {
			t.Fatalf("save %s: %v", value, err)
		}
	}
	save(platformconfig.Values{}, signalconfig.AddressFull)
	if n := sinkChangedRows(t, pool); n != 1 {
		t.Fatalf("switching to full: %d platform.sink_changed rows, want 1", n)
	}
	save(platformconfig.Values{signalconfig.KeySecuritySignalsAddressTruncation: signalconfig.AddressFull}, signalconfig.AddressTruncated)
	if n := sinkChangedRows(t, pool); n != 1 {
		t.Fatalf("switching back: %d platform.sink_changed rows, want still 1", n)
	}
	events := projectOverrideEvents(t, pool)
	if len(events) != 2 || !strings.Contains(events[0], "sink_widened:address_full") || strings.Contains(events[1], "sink_widened") {
		t.Fatalf("config.changed events %q, want two, the first marked as widening", events)
	}
}
