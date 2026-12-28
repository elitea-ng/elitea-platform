package securitysignal_test

// Severity overrides at ingest (ADR-0058 decisions 2 and 8, issue 2337)
// against a real PostgreSQL built from the migration corpus: signal.severity
// is the value after the overrides and signal.default_severity stays the
// registry value. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

func authzDenied(projectID int64) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](uint64(projectID)),
		Actor: securitysignal.InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "affected"},
		Type:  "access.authz_denied", Disposition: securitysignal.DispositionRejected,
	}
}

// steppingClock moves each ingest past the longest coalescing window, so
// every signal is a ledger row of its own.
func steppingClock() func() time.Time {
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	return func() time.Time {
		at = at.Add(securitysignal.MaxWindow + time.Second)
		return at
	}
}

func severitiesOf(t *testing.T, row securitysignal.Row) (string, string) {
	t.Helper()
	var c struct {
		Signal struct {
			Severity        string `json:"severity"`
			DefaultSeverity string `json:"default_severity"`
		} `json:"signal"`
	}
	if err := json.Unmarshal(row.Canonical, &c); err != nil {
		t.Fatal(err)
	}
	return c.Signal.Severity, c.Signal.DefaultSeverity
}

func ingest(t *testing.T, pool *pgxpool.Pool, ing *securitysignal.Ingester, in securitysignal.Input) (securitysignal.Row, error) {
	t.Helper()
	var row securitysignal.Row
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		row, _, err = ing.IngestWithOutcome(context.Background(), tx, in)
		return err
	})
	return row, err
}

func savePlatformOverrides(t *testing.T, pool *pgxpool.Pool, entries ...string) {
	t.Helper()
	encoded, _ := json.Marshal(entries)
	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), 'operator@example.com')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`,
		signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsSeverityOverrides, string(encoded)); err != nil {
		t.Fatalf("save the platform overrides: %v", err)
	}
}

func TestSeverityOverridesApplyAtIngest(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	cache := signalconfig.NewSeverityOverrideCache(signalconfig.SeverityOverrideCacheConfig{
		Projects: signalconfig.ListSecuritySignalProjectOverridesVia,
	})
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: securitysignal.KeysForTest(), Overrides: cache, Now: steppingClock(),
	})

	// No override: the registry value in both fields.
	if err := cache.Prime(ctx, pool); err != nil {
		t.Fatalf("prime: %v", err)
	}
	row, err := ingest(t, pool, ing, authzDenied(41))
	if err != nil {
		t.Fatal(err)
	}
	if sev, def := severitiesOf(t, row); sev != "low" || def != "low" {
		t.Fatalf("no override: severity %s, default %s", sev, def)
	}

	// A platform override raises access.authz_denied from low to high.
	savePlatformOverrides(t, pool, "access.authz_denied=high")
	cache.Invalidate()
	row, err = ingest(t, pool, ing, authzDenied(41))
	if err != nil {
		t.Fatal(err)
	}
	if sev, def := severitiesOf(t, row); sev != "high" || def != "low" {
		t.Fatalf("platform override: severity %s, default %s; want high, low", sev, def)
	}

	// A project override above the platform value: that project's rows get
	// it, another project's keep the platform value.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return signalconfig.SetSecuritySignalProjectOverrideTx(ctx, tx, nil, objectids.V4FromTestNumber[objectids.ProjectID](uint64(41)),
			signalconfig.SeverityOverride{Type: "access.authz_denied", Severity: securitysignal.SeverityCritical}, objectids.UserIDFromTestNumber(7))
	}); err != nil {
		t.Fatalf("project override: %v", err)
	}
	cache.Invalidate()
	row, err = ingest(t, pool, ing, authzDenied(41))
	if err != nil {
		t.Fatal(err)
	}
	if sev, def := severitiesOf(t, row); sev != "critical" || def != "low" {
		t.Fatalf("project override: severity %s, default %s; want critical, low", sev, def)
	}
	row, err = ingest(t, pool, ing, authzDenied(42))
	if err != nil {
		t.Fatal(err)
	}
	if sev, _ := severitiesOf(t, row); sev != "high" {
		t.Fatalf("another project: severity %s, want the platform's high", sev)
	}
}

// Before any set was read, a signal is refused with the counted reason
// severity_overrides, never stored with the registry severity; the caller's
// transaction stays usable. A later good read serves.
func TestIngestRefusesWhileOverridesWereNeverRead(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	failing := true
	cache := signalconfig.NewSeverityOverrideCache(signalconfig.SeverityOverrideCacheConfig{
		Projects: func(ctx context.Context, q platformconfig.QueryFunc) ([]signalconfig.ProjectSeverityOverride, error) {
			if failing {
				return nil, errors.New("project store unavailable")
			}
			return signalconfig.ListSecuritySignalProjectOverridesVia(ctx, q)
		},
	})
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest(), Overrides: cache})
	in := authzDenied(43)
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := ing.IngestWithOutcome(ctx, tx, in)
		var re *securitysignal.RejectError
		if !errors.As(err, &re) || re.Reason != securitysignal.ReasonSeverityOverrides {
			t.Errorf("first read failed: err = %v, want a refusal with reason %s", err, securitysignal.ReasonSeverityOverrides)
		}
		// The transaction is still usable.
		var one int
		return tx.QueryRow(ctx, `SELECT 1`).Scan(&one)
	})
	if err != nil {
		t.Fatalf("the caller's transaction broke: %v", err)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, in.EventID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("a refused signal was stored")
	}
	failing = false
	if _, err := ingest(t, pool, ing, authzDenied(43)); err != nil {
		t.Fatalf("after a good read: %v", err)
	}
}
