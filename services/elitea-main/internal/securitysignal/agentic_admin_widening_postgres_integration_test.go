package securitysignal_test

// The agentic administration switchboard's widening (ADR-0064 section 9,
// issue 3809) against a real migrated PostgreSQL, through the real writer:
// turning a switch on or raising a limit gives one config.changed event and
// exactly one platform.control_disabled with the label
// change:agentic_admin_widened in the write's transaction; turning a switch
// off, lowering a limit and saving the same value again give the event and no
// signal. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// saveAgenticSection writes keys of the agentic_administration section and
// its config.changed event in one transaction, as the admin Configuration
// save does (validate, read the prior values, store, record).
func saveAgenticSection(t *testing.T, pool *pgxpool.Pool, values map[string]any) {
	t.Helper()
	ctx := t.Context()
	raw, _ := json.Marshal(values)
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if reason := agenticadmin.ValidateValues(saved); reason != "" {
		t.Fatalf("the save is refused: %s", reason)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		prior, err := platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return tx.Query(ctx, sql, args...)
		}, agenticadmin.Section)
		if err != nil {
			return err
		}
		for key, value := range saved {
			encoded, _ := json.Marshal(value)
			if _, err := tx.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), 'operator')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
				agenticadmin.Section, key, string(encoded)); err != nil {
				return err
			}
		}
		return signalconfig.RecordAgenticAdministrationConfigChangeTx(ctx, tx, prior, saved, "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007")
	}); err != nil {
		t.Fatalf("save %v: %v", values, err)
	}
}

func TestAgenticAdministrationWideningRaisesControlDisabled(t *testing.T) {
	const action = signalconfig.ActionAgenticAdministrationConfigChanged
	const widened = securitysignal.ChangeAgenticAdminWidened
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	if _, err := pool.Exec(t.Context(), `DELETE FROM centry.platform_config WHERE section = 'agentic_administration'`); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name   string
		save   map[string]any
		raises bool
	}{
		{"turn the endpoint on", map[string]any{"enabled": true}, true},
		{"save it again", map[string]any{"enabled": true}, false},
		{"turn the assistant on", map[string]any{"assistant_enabled": true}, true},
		{"turn personal data on", map[string]any{"personal_data_external": true}, true},
		{"mark the model internal", map[string]any{"assistant_model_internal": true}, true},
		{"turn writes on", map[string]any{"writes_enabled": true}, true},
		{"turn the client apply on", map[string]any{"critical_in_client": true}, true},
		{"change the model name", map[string]any{"assistant_model": "any-model"}, false},
		{"lower a rate limit", map[string]any{"rate_limit_plans_per_hour": 5}, false},
		{"raise it, still under the ceiling", map[string]any{"rate_limit_plans_per_hour": 20}, true},
		{"raise it to the ceiling", map[string]any{"rate_limit_plans_per_hour": 120}, true},
		{"lower a pending cap", map[string]any{"pending_plans_per_person": 3}, false},
		{"raise it back", map[string]any{"pending_plans_per_person": 20}, true},
		{"turn the assistant off", map[string]any{"assistant_enabled": false}, false},
		{"turn writes off", map[string]any{"writes_enabled": false, "critical_in_client": false}, false},
		{"turn the endpoint off", map[string]any{"enabled": false}, false},
	}
	events := 0
	var want []string
	for _, step := range steps {
		saveAgenticSection(t, pool, step.save)
		if step.raises {
			want = append(want, widened)
		}
		events = expectStep(t, pool, step.name, action, events, want)
	}
	// Every widening is at the severity of the registry, high.
	got := securitysignal.ControlDisabledSeveritiesForTest(t, pool)
	if len(got) != len(want) || slices.ContainsFunc(got, func(s string) bool { return s != "high" }) {
		t.Fatalf("severities %q, want %d high", got, len(want))
	}
}

// Turning on a setting while the endpoint is off is still a widening, raised
// when it is saved, not when a later save turns the endpoint on.
func TestAgenticAdministrationWideningCountsASettingBehindAnOffEndpoint(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	if _, err := pool.Exec(t.Context(), `DELETE FROM centry.platform_config WHERE section = 'agentic_administration'`); err != nil {
		t.Fatal(err)
	}
	saveAgenticSection(t, pool, map[string]any{"writes_enabled": true})
	expectStep(t, pool, "writes behind an off endpoint", signalconfig.ActionAgenticAdministrationConfigChanged, 0,
		[]string{securitysignal.ChangeAgenticAdminWidened})
}
