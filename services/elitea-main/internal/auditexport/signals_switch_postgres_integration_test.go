package auditexport

// The per-sink security signal switch against a real PostgreSQL and the test
// SIEM receivers of E0.19 (ADR-0058 E0.8b, issue 2633): after an upgrade the
// environment sinks receive no signal until the variable turns them on, and
// Main logs one notice per sink; on a fresh install they receive signals
// until the variable turns them off; the sink record's column decides when
// the variable is unset; with the whole-feature gate off nothing leaves on
// any sink whatever the switch says. Also: shared 0313 adds the column to a
// database at the previous head and to an empty one. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const signalSwitchMigration = "shared/0313_audit_export_sink_signal_switch.sql"

// lockedBuffer is a log sink the relay writes to and the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// setInstallFresh sets the install fact the sink records take when the
// first relay pass creates them.
func setInstallFresh(t *testing.T, pool *pgxpool.Pool, fresh bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.audit_export_install SET fresh = $1`, fresh); err != nil {
		t.Fatal(err)
	}
}

// switchRelay is the signal relay with the variable (nil: unset) and a
// logger the test reads.
func (h *signalHarness) switchRelay(t *testing.T, variable *bool, logs *lockedBuffer) *AuditEventsRelay {
	t.Helper()
	relay, err := NewSignalsRelay(h.pool, AuditEventsConfig{
		Sinks: h.sinks, BatchSize: 50, SignalsVariable: variable,
		Logger: slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

func (h *signalHarness) signalsReceived(t *testing.T) (otlp, webhook int) {
	t.Helper()
	count := func(got []receivedEnvelope) int {
		n := 0
		for _, e := range got {
			if e.Source == string(SourceSecuritySignal) {
				n++
			}
		}
		return n
	}
	return count(h.otlpEnvelopes(t)), count(h.webhookEnvelopes(t))
}

func (h *signalHarness) signalPositions(t *testing.T) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = $1`, StreamSecuritySignals).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func drainOnce(t *testing.T, relay *AuditEventsRelay) {
	t.Helper()
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// offNotices counts the off notices per sink in the log.
func offNotices(logs string) map[string]int {
	out := map[string]int{}
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, "security signals are off for this sink") {
			continue
		}
		for _, sink := range []string{"otlp", "webhook"} {
			if strings.Contains(line, `"sink":"`+sink+`"`) {
				out[sink]++
			}
		}
	}
	return out
}

func boolPtr(b bool) *bool { return &b }

func TestSignalSwitchAfterAnUpgrade(t *testing.T) {
	t.Run("unset: no signal, one notice per sink", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, false)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, nil, logs)
		drainOnce(t, relay)
		appendSignals(t, h.pool, 7, 2)
		appendSignals(t, h.pool, 0, 1)
		drainOnce(t, relay)
		drainOnce(t, relay)
		if o, w := h.signalsReceived(t); o+w != 0 {
			t.Fatalf("signals left after an upgrade with the variable unset: otlp %d, webhook %d", o, w)
		}
		if n := h.signalPositions(t); n != 0 {
			t.Fatalf("%d signal positions for sinks with signals off", n)
		}
		notices := offNotices(logs.String())
		if notices["otlp"] != 1 || notices["webhook"] != 1 {
			t.Fatalf("off notices %v, want one per sink over three passes; log:\n%s", notices, logs.String())
		}
		for _, want := range []string{`"reason":"upgrade_default"`, `"turn_on_with":"` + SignalsSettingName + `"`} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("the notice does not carry %s; log:\n%s", want, logs.String())
			}
		}
	})
	t.Run("variable true: signals", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, false)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, boolPtr(true), logs)
		drainOnce(t, relay)
		want := append(appendSignals(t, h.pool, 7, 2), appendSignals(t, h.pool, 0, 1)...)
		drainOnce(t, relay)
		assertReceived(t, "otlp", h.otlpEnvelopes(t), want)
		assertReceived(t, "webhook", h.webhookEnvelopes(t), want)
		if n := offNotices(logs.String()); len(n) != 0 {
			t.Fatalf("off notices %v with signals on", n)
		}
	})
	t.Run("column true, variable unset: signals", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, false)
		relay := h.switchRelay(t, nil, &lockedBuffer{})
		drainOnce(t, relay) // makes the records, signals off
		if _, err := h.pool.Exec(context.Background(),
			`UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = true WHERE name IN ('otlp', 'webhook')`); err != nil {
			t.Fatal(err)
		}
		drainOnce(t, relay) // read at the pass: the sinks start at the newest signal
		want := appendSignals(t, h.pool, 7, 2)
		drainOnce(t, relay)
		assertReceived(t, "otlp", h.otlpEnvelopes(t), want)
		assertReceived(t, "webhook", h.webhookEnvelopes(t), want)
	})
}

func TestSignalSwitchOnAFreshInstall(t *testing.T) {
	t.Run("unset: signals", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, true)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, nil, logs)
		drainOnce(t, relay)
		want := append(appendSignals(t, h.pool, 7, 2), appendSignals(t, h.pool, 0, 1)...)
		drainOnce(t, relay)
		assertReceived(t, "otlp", h.otlpEnvelopes(t), want)
		assertReceived(t, "webhook", h.webhookEnvelopes(t), want)
		if n := offNotices(logs.String()); len(n) != 0 {
			t.Fatalf("off notices %v on a fresh install", n)
		}
	})
	t.Run("variable false: no signal", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, true)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, boolPtr(false), logs)
		drainOnce(t, relay)
		appendSignals(t, h.pool, 7, 2)
		drainOnce(t, relay)
		if o, w := h.signalsReceived(t); o+w != 0 {
			t.Fatalf("signals left with the variable false: otlp %d, webhook %d", o, w)
		}
		if !strings.Contains(logs.String(), `"reason":"variable"`) {
			t.Fatalf("the notice does not name the variable; log:\n%s", logs.String())
		}
	})
	t.Run("switched off later: positions released", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, true)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, nil, logs)
		drainOnce(t, relay)
		if n := h.signalPositions(t); n == 0 {
			t.Fatal("no signal position with signals on")
		}
		if _, err := h.pool.Exec(context.Background(),
			`UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = false WHERE name = 'webhook'`); err != nil {
			t.Fatal(err)
		}
		want := appendSignals(t, h.pool, 7, 1)
		drainOnce(t, relay)
		assertReceived(t, "otlp", h.otlpEnvelopes(t), want)
		if _, w := h.signalsReceived(t); w != 0 {
			t.Fatalf("the webhook received %d signals after its switch went off", w)
		}
		var webhookPositions int
		if err := h.pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = $1 AND k.name = 'webhook'`, StreamSecuritySignals).Scan(&webhookPositions); err != nil {
			t.Fatal(err)
		}
		if webhookPositions != 0 {
			t.Fatalf("%d signal positions kept for a sink with signals off", webhookPositions)
		}
		drainOnce(t, relay) // stays off: no second notice
		if n := offNotices(logs.String()); n["webhook"] != 1 || n["otlp"] != 0 {
			t.Fatalf("off notices %v after one on-to-off change, want webhook 1; log:\n%s", n, logs.String())
		}
		// On, then off again in the same process: noticed again.
		for _, on := range []bool{true, false} {
			if _, err := h.pool.Exec(context.Background(),
				`UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = $1 WHERE name = 'webhook'`, on); err != nil {
				t.Fatal(err)
			}
			drainOnce(t, relay)
		}
		if n := offNotices(logs.String()); n["webhook"] != 2 {
			t.Fatalf("off notices %v after off, on, off, want webhook 2; log:\n%s", n, logs.String())
		}
		if !strings.Contains(logs.String(), `"reason":"sink_setting"`) {
			t.Fatalf("the notice does not name the sink setting; log:\n%s", logs.String())
		}
	})
	t.Run("record without an install fact: off, named as such", func(t *testing.T) {
		h := newSignalHarness(t)
		setInstallFresh(t, h.pool, true)
		logs := &lockedBuffer{}
		relay := h.switchRelay(t, nil, logs)
		drainOnce(t, relay)
		if _, err := h.pool.Exec(context.Background(),
			`UPDATE elitea_runtime.audit_export_sinks SET seeded_fresh = NULL WHERE name = 'otlp'`); err != nil {
			t.Fatal(err)
		}
		appendSignals(t, h.pool, 7, 1)
		drainOnce(t, relay)
		if o, _ := h.signalsReceived(t); o != 0 {
			t.Fatalf("otlp received %d signals with no install fact", o)
		}
		if !strings.Contains(logs.String(), `"reason":"no_install_fact"`) {
			t.Fatalf("the notice does not say no_install_fact; log:\n%s", logs.String())
		}
	})
}

// With ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED false no signal leaves on any
// sink, whatever the per-sink switch says: the variable true, the column
// true and a fresh install.
func TestSignalSwitchNeverOpensTheClosedGate(t *testing.T) {
	h := newSignalHarness(t)
	ctx := context.Background()
	setInstallFresh(t, h.pool, true)
	keys := filepath.Join(t.TempDir(), "keys.json")
	raw := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`,
		signalTestKey.ID, signalTestKey.Secret, signalTestKey.Created.Format(time.RFC3339))
	if err := os.WriteFile(keys, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		EnvOTLPEndpoint: h.otlpURL, EnvWebhookURL: h.hookURL, EnvWebhookKeysFile: keys,
		EnvEgressAllowlist: "127.0.0.1", EnvSecuritySignals: "false", EnvSignalsEnabled: "true",
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SecuritySignals || cfg.SignalsEnabled == nil || !*cfg.SignalsEnabled {
		t.Fatalf("read gate %v, switch %v", cfg.SecuritySignals, cfg.SignalsEnabled)
	}
	svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	drain := func() {
		for _, r := range relays {
			if _, err := r.Drain(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	drain()
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = true`); err != nil {
		t.Fatal(err)
	}
	appendSignals(t, h.pool, 7, 2)
	appendSignals(t, h.pool, 0, 1)
	drain()
	if o, w := h.signalsReceived(t); o+w != 0 {
		t.Fatalf("signals left with the gate off: otlp %d, webhook %d", o, w)
	}
	if n := h.signalPositions(t); n != 0 {
		t.Fatalf("%d signal positions with the gate off", n)
	}
}

var (
	preSignalSwitchOnce     sync.Once
	preSignalSwitchTemplate string
	preSignalSwitchErr      error
)

func hasSignalSwitchColumn(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = 'audit_export_sinks'
   AND column_name = 'signals_enabled' AND is_nullable = 'YES' AND data_type = 'boolean'
   AND column_default IS NULL)`).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestSignalSwitchMigration(t *testing.T) {
	t.Run("empty database", func(t *testing.T) {
		// The export template is an empty database migrated to the head.
		pool := newExportPool(t)
		if !hasSignalSwitchColumn(t, pool) {
			t.Fatal("no nullable boolean signals_enabled on a database migrated from empty")
		}
	})
	t.Run("database at the previous head", func(t *testing.T) {
		databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
		if databaseURL == "" {
			t.Skipf("set %s to run the audit export integration tests", databaseURLEnv)
		}
		preSignalSwitchOnce.Do(func() {
			bootstrap, err := os.ReadFile(bootstrapSchema)
			if err != nil {
				preSignalSwitchErr = err
				return
			}
			ctx, cancel := dbtest.BuildContext(context.Background())
			defer cancel()
			adminPool, err := pgxpool.New(ctx, databaseURL)
			if err != nil {
				preSignalSwitchErr = err
				return
			}
			defer adminPool.Close()
			preSignalSwitchTemplate, preSignalSwitchErr = dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{
				Files: withoutFile{FS: platformmigrations.Files, skip: []string{signalSwitchMigration}},
				Seed:  string(bootstrap),
			})
		})
		if preSignalSwitchErr != nil {
			t.Fatalf("build the pre-0313 template: %v", preSignalSwitchErr)
		}
		pool := newExportPoolFrom(t, preSignalSwitchTemplate)
		ctx := context.Background()
		if hasSignalSwitchColumn(t, pool) {
			t.Fatal("the pre-0313 database already has signals_enabled")
		}
		// An existing sink record keeps its row and reads NULL (unset).
		if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, seeded_fresh)
VALUES ('otlp', 'otlp', 'operator', false)`); err != nil {
			t.Fatal(err)
		}
		if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
			t.Fatalf("apply 0313: %v", err)
		}
		body, err := fs.ReadFile(platformmigrations.Files, signalSwitchMigration)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("re-apply 0313: %v", err)
		}
		if !hasSignalSwitchColumn(t, pool) {
			t.Fatal("0313 did not add a nullable boolean signals_enabled")
		}
		var column *bool
		if err := pool.QueryRow(ctx, `SELECT signals_enabled FROM elitea_runtime.audit_export_sinks WHERE name = 'otlp'`).Scan(&column); err != nil {
			t.Fatal(err)
		}
		if column != nil {
			t.Fatalf("an existing record reads %v, want NULL", *column)
		}
	})
}

// A fresh install that sets neither the gate nor the per-sink switch exports
// the signals on both environment sinks (ADR-0058 E0.9b, issue 2634): the
// gate is on by default and the fresh-install default turns each sink on.
func TestFreshInstallExportsSignalsByDefault(t *testing.T) {
	h := newSignalHarness(t)
	ctx := context.Background()
	setInstallFresh(t, h.pool, true)
	keys := filepath.Join(t.TempDir(), "keys.json")
	raw := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`,
		signalTestKey.ID, signalTestKey.Secret, signalTestKey.Created.Format(time.RFC3339))
	if err := os.WriteFile(keys, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		EnvOTLPEndpoint: h.otlpURL, EnvWebhookURL: h.hookURL, EnvWebhookKeysFile: keys,
		EnvEgressAllowlist: "127.0.0.1",
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SecuritySignals || cfg.SignalsEnabled != nil {
		t.Fatalf("read gate %v, switch %v; want the gate on and the switch unset", cfg.SecuritySignals, cfg.SignalsEnabled)
	}
	svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	drain := func() {
		for _, r := range relays {
			if _, err := r.Drain(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	drain()
	appendSignals(t, h.pool, 7, 2)
	appendSignals(t, h.pool, 0, 1)
	drain()
	if o, w := h.signalsReceived(t); o == 0 || w == 0 {
		t.Fatalf("a fresh install with defaults: otlp %d, webhook %d signals; want both sinks to receive them", o, w)
	}
}
