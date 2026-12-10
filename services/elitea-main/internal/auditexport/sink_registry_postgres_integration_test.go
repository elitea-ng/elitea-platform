package auditexport

// The sink registry (ADR-0058 E4.1a, issue 2388) against a real PostgreSQL:
// the upgrade from the environment sinks, operator sinks from a sinks file,
// a record's version picked up without a restart, a disabled record, and an
// operator entry removed. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

var registryKey = exporttest.SigningKey{ID: "reg-1", Secret: []byte("registry-export-secret-registry-0"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

// registryHarness boots services from configurations, as elitea-main does.
type registryHarness struct {
	pool    *pgxpool.Pool
	secrets string
	logger  *slog.Logger
}

func newRegistryHarness(t *testing.T) *registryHarness {
	t.Helper()
	h := &registryHarness{pool: newExportPool(t), secrets: t.TempDir(), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	keys := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`,
		registryKey.ID, registryKey.Secret, registryKey.Created.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(h.secrets, "keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// webhookEntry is a sinks file entry for a loopback receiver.
func webhookEntry(name, url string) string {
	return fmt.Sprintf(`{"name":%q,"type":"webhook","url":%q,"keysFile":"keys.json","options":{"egressAllowlist":["127.0.0.1"]}}`, name, url)
}

// boot builds a service from env and, when entries is not nil, a sinks file
// listing them, and returns its admin_audit relay.
func (h *registryHarness) boot(t *testing.T, env map[string]string, entries ...string) (*Service, *AuditEventsRelay) {
	t.Helper()
	values := map[string]string{EnvAuditEvents: "true", EnvRunSteps: "false", EnvSecuritySignals: "false"}
	for k, v := range env {
		values[k] = v
	}
	if entries != nil {
		path := filepath.Join(t.TempDir(), "sinks.json")
		body := fmt.Sprintf(`{"secretsDir":%q,"sinks":[%s]}`, h.secrets, strings.Join(entries, ","))
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		values[EnvSinksFile] = path
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := values[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := Build(context.Background(), cfg, Deps{DB: h.pool, Logger: h.logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	relays[0].cfg.BatchSize = 50
	t.Cleanup(relays[0].Close)
	return svc, relays[0]
}

// drainFor drains until every receiver holds want, or fails.
func drainFor(t *testing.T, relay *AuditEventsRelay, want []string, receivers ...*exporttest.WebhookReceiver) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatalf("drain: %v", err)
		}
		done := true
		for _, r := range receivers {
			for _, id := range want {
				if r.Delivered(id) == 0 {
					done = false
				}
			}
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the events did not reach every receiver")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func eventIDs(ids []int64) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = AuditEventID(id)
	}
	return out
}

func sinkPosition(t *testing.T, pool *pgxpool.Pool, sink string) (position, bool) {
	t.Helper()
	var at position
	err := pool.QueryRow(context.Background(),
		`SELECT c.last_txid, c.last_id FROM elitea_runtime.audit_export_cursors c
		   JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
		  WHERE c.stream = 'admin_audit' AND k.name = $1 AND c.partition_key = ''`, sink).Scan(&at.txid, &at.id)
	if err != nil {
		return position{}, false
	}
	return at, true
}

// An upgrade with only the old variables set exports with no gap and no
// replay: the environment sink keeps its record and its position, nothing
// before the position is sent again, and the rows written while it was down
// are delivered once.
func TestSinkRegistryUpgradeFromTheEnvironmentSinksHasNoGapAndNoReplay(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	keysFile := filepath.Join(h.secrets, "keys.json")
	envSinks := map[string]string{EnvWebhookURL: receiver.URL(), EnvWebhookKeysFile: keysFile, EnvEgressAllowlist: "127.0.0.1"}

	// The previous release: a fixed environment sink, a position at P.
	legacy := newRelay(t, h.pool, Wrap(newTestWebhook(t, receiver.URL(), fixedKeys(SigningKey(registryKey)), nil), PipelineConfig{}), nil)
	if _, err := legacy.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	before := insertAudit(t, h.pool, 3, 0)
	drainFor(t, legacy, eventIDs(before), receiver)
	legacy.Close()
	var idBefore string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'webhook'`).Scan(&idBefore); err != nil {
		t.Fatal(err)
	}
	at, _ := sinkPosition(t, h.pool, "webhook")

	// Rows written during the restart.
	during := insertAudit(t, h.pool, 2, 0)

	// The new release with the same variables and no sinks file.
	_, relay := h.boot(t, envSinks)
	var idAfter string
	var version int64
	if err := h.pool.QueryRow(ctx, `SELECT id::text, version FROM elitea_runtime.audit_export_sinks WHERE name = 'webhook'`).Scan(&idAfter, &version); err != nil {
		t.Fatal(err)
	}
	if idAfter != idBefore || version != 1 {
		t.Fatalf("the environment record changed: id %s -> %s, version %d", idBefore, idAfter, version)
	}
	if got, _ := sinkPosition(t, h.pool, "webhook"); got != at {
		t.Fatalf("the boot moved the position: %v -> %v", at, got)
	}
	drainFor(t, relay, eventIDs(during), receiver)
	for _, id := range eventIDs(before) {
		if n := receiver.Delivered(id); n != 1 {
			t.Fatalf("event %s from before the upgrade delivered %d times; want no replay", id, n)
		}
	}
	for _, id := range eventIDs(during) {
		if n := receiver.Delivered(id); n != 1 {
			t.Fatalf("event %s written during the restart delivered %d times; want once", id, n)
		}
	}
}

// Two operator sinks from a sinks file both deliver, each from its own
// position; a sink that is down does not hold the other back.
func TestSinkRegistryTwoOperatorSinksDeliverFromTheirOwnPositions(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	eu, us := exporttest.NewWebhookReceiver(t, registryKey), exporttest.NewWebhookReceiver(t, registryKey)
	_, relay := h.boot(t, nil, webhookEntry("siem_eu", eu.URL()), webhookEntry("siem_us", us.URL()))

	var records int
	if err := h.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_sinks
 WHERE origin = 'operator' AND type = 'webhook' AND name IN ('siem_eu', 'siem_us') AND target IS NOT NULL
   AND options->>'keysFile' = 'keys.json' AND auth_mode = 'hmac' AND format = 'elitea' AND framing = 'envelope'`).Scan(&records); err != nil || records != 2 {
		t.Fatalf("operator records = %d (%v); want two with their definitions", records, err)
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	first := insertAudit(t, h.pool, 3, 0)
	drainFor(t, relay, eventIDs(first), eu, us)

	// siem_us answers 503 to its next requests: an outage.
	outage := make([]int, 60)
	for i := range outage {
		outage[i] = 503
	}
	us.SetStatus(outage...)
	usAt, _ := sinkPosition(t, h.pool, "siem_us")
	second := insertAudit(t, h.pool, 2, 0)
	deadline := time.Now().Add(20 * time.Second)
	for eu.Delivered(eventIDs(second)[1]) == 0 {
		_, _ = relay.Drain(ctx)
		if time.Now().After(deadline) {
			t.Fatal("the healthy sink was held back by the one that is down")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got, _ := sinkPosition(t, h.pool, "siem_us"); got != usAt {
		t.Fatalf("the position of the sink that is down moved: %v -> %v", usAt, got)
	}
	for _, id := range eventIDs(second) {
		if us.Delivered(id) != 0 {
			t.Fatalf("the sink that is down received %s", id)
		}
	}
	us.SetStatus()
	drainFor(t, relay, eventIDs(second), us)
	euAt, _ := sinkPosition(t, h.pool, "siem_eu")
	usAt, _ = sinkPosition(t, h.pool, "siem_us")
	if euAt != usAt {
		t.Fatalf("after recovery the positions differ: %v and %v", euAt, usAt)
	}
}

// A change of a record's version is picked up at the next pass without a
// restart; a disabled record stops receiving and its position does not move.
func TestSinkRegistryVersionChangeAndDisableApplyWithoutARestart(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	old, moved := exporttest.NewWebhookReceiver(t, registryKey), exporttest.NewWebhookReceiver(t, registryKey)
	_, relay := h.boot(t, nil, webhookEntry("siem", old.URL()))
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	first := insertAudit(t, h.pool, 2, 0)
	drainFor(t, relay, eventIDs(first), old)

	// An administrator form (E4.3) or a new sinks file changes the target:
	// the trigger bumps the version.
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET target = $1 WHERE name = 'siem'`, moved.URL()); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := h.pool.QueryRow(ctx, `SELECT version FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after a target change = %d (%v); want 2", version, err)
	}
	second := insertAudit(t, h.pool, 2, 0)
	drainFor(t, relay, eventIDs(second), moved)
	for _, id := range eventIDs(second) {
		if old.Delivered(id) != 0 {
			t.Fatalf("event %s went to the old target after the version changed", id)
		}
	}

	// The counter moving does not bump the version.
	if err := h.pool.QueryRow(ctx, `SELECT version FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after deliveries = %d (%v); a delivery must not bump it", version, err)
	}

	// What is read per pass or per batch rebuilds nothing.
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = true, identity_mode = 'identified', pseudonym_key_id = 'k1' WHERE name = 'siem'`); err != nil {
		t.Fatal(err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT version FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after a switch and identity edit = %d (%v); want 2 (no rebuild)", version, err)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET enabled = false WHERE name = 'siem'`); err != nil {
		t.Fatal(err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT version FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after disabling = %d (%v); want 2", version, err)
	}
	at, ok := sinkPosition(t, h.pool, "siem")
	if !ok {
		t.Fatal("the sink has no position")
	}
	third := insertAudit(t, h.pool, 2, 0)
	for i := 0; i < 5; i++ {
		if _, err := relay.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range eventIDs(third) {
		if moved.Delivered(id) != 0 {
			t.Fatalf("a disabled sink received %s", id)
		}
	}
	if got, ok := sinkPosition(t, h.pool, "siem"); !ok || got != at {
		t.Fatalf("the disabled sink's position moved: %v -> %v (present %v)", at, got, ok)
	}
}

// Removing an operator entry deletes its record and its positions at the
// next boot; a name another origin holds refuses the boot.
func TestSinkRegistryRemovingAnEntryDeletesTheRecordAndItsPositions(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	eu, us := exporttest.NewWebhookReceiver(t, registryKey), exporttest.NewWebhookReceiver(t, registryKey)
	svc, relay := h.boot(t, nil, webhookEntry("siem_eu", eu.URL()), webhookEntry("siem_us", us.URL()))
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	relay.Close()
	_ = svc.Close(ctx)
	h.boot(t, nil, webhookEntry("siem_eu", eu.URL()))
	var records, cursors int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE name = 'siem_us'`).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if err := h.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  LEFT JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE k.id IS NULL`).Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	if records != 0 || cursors != 0 {
		t.Fatalf("after removing siem_us: %d records, %d orphan positions; want none", records, cursors)
	}
	if _, ok := sinkPosition(t, h.pool, "siem_eu"); !ok {
		t.Fatal("the remaining sink lost its position")
	}

	// An administrator record (E4.3a) holds a name: a sinks file entry of
	// that name refuses the boot and names it.
	if _, err := h.pool.Exec(ctx, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled) VALUES ('siem_admin', 'webhook', 'administrator', false)`); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sinks.json")
	body := fmt.Sprintf(`{"secretsDir":%q,"sinks":[%s]}`, h.secrets, webhookEntry("siem_admin", eu.URL()))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) {
		v, ok := map[string]string{EnvSinksFile: path}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Build(ctx, cfg, Deps{DB: h.pool, Logger: h.logger})
	if !errors.Is(err, ErrSinkNameTaken) || !strings.Contains(err.Error(), `"siem_admin" (an administrator sink)`) {
		t.Fatalf("Build with a taken name: %v", err)
	}
}

// Only the replica that booted last re-asserts the operator records: a
// replica still on the previous sinks file does not bring back an entry the
// newer configuration removed.
func TestSinkRegistryOnlyTheLatestBootReassertsTheRecords(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	eu, us := exporttest.NewWebhookReceiver(t, registryKey), exporttest.NewWebhookReceiver(t, registryKey)
	older, _ := h.boot(t, nil, webhookEntry("siem_eu", eu.URL()), webhookEntry("siem_us", us.URL()))
	h.boot(t, nil, webhookEntry("siem_eu", eu.URL()))
	older.sinks.lastSync = time.Time{}
	if _, err := older.sinks.Sinks(ctx); err != nil {
		t.Fatal(err)
	}
	var records int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE name = 'siem_us'`).Scan(&records); err != nil || records != 0 {
		t.Fatalf("the older replica re-created a removed sink (%d records, %v)", records, err)
	}
}

// A sink an operator adds has its signal switch off until the entry states
// it, on a fresh install too: it is a new path out.
func TestSinkRegistryAnOperatorSinkReceivesNoSignalUntilTurnedOn(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	setInstallFresh(t, h.pool, true)
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	h.boot(t, nil, webhookEntry("siem", receiver.URL()), webhookEntry("siem_on", receiver.URL())[:len(webhookEntry("siem_on", receiver.URL()))-1]+`,"signalsEnabled":true}`)
	got := map[string]bool{}
	rows, err := h.pool.Query(ctx, `SELECT name, signals_enabled, seeded_fresh FROM elitea_runtime.audit_export_sinks WHERE name IN ('siem', 'siem_on')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			name          string
			column, fresh *bool
		)
		if err := rows.Scan(&name, &column, &fresh); err != nil {
			t.Fatal(err)
		}
		on, _ := SignalSwitch(nil, column, fresh)
		got[name] = on
	}
	if got["siem"] || !got["siem_on"] {
		t.Fatalf("signal switches on a fresh install = %v; want siem off (unstated) and siem_on on", got)
	}
}

// Under a pseudonymous deployment default, an entry that states no mode is
// pseudonymous, so a name its key file cannot carry refuses the boot.
func TestSinkRegistryRefusesAPseudonymousDefaultForANameWithoutAKeyFile(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	// centry.platform_config comes from the bootstrap schema, not the
	// ledgered corpus the test database holds.
	if _, err := h.pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(IdentityPseudonymous)
	if _, err := h.pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')
	   ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
		signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsDefaultIdentityMode, string(raw)); err != nil {
		t.Fatal(err)
	}
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	path := filepath.Join(t.TempDir(), "sinks.json")
	body := fmt.Sprintf(`{"secretsDir":%q,"sinks":[%s]}`, h.secrets, webhookEntry("siem_eu", receiver.URL()))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := map[string]string{EnvSinksFile: path}[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	_, err = Build(ctx, cfg, Deps{DB: h.pool, Logger: h.logger})
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), `sink "siem_eu"`) || !strings.Contains(err.Error(), "pseudonymous") {
		t.Fatalf("Build = %v; want a refusal that names siem_eu", err)
	}
	body = fmt.Sprintf(`{"secretsDir":%q,"sinks":[%s]}`, h.secrets, webhookEntry("siemeu", receiver.URL()))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = ConfigFromEnv(func(k string) (string, bool) { v, ok := map[string]string{EnvSinksFile: path}[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.logger})
	if err != nil {
		t.Fatalf("a key-file name under the pseudonymous default: %v", err)
	}
	_ = svc.Close(ctx)
	var mode string
	if err := h.pool.QueryRow(ctx, `SELECT identity_mode FROM elitea_runtime.audit_export_sinks WHERE name = 'siemeu'`).Scan(&mode); err != nil || mode != IdentityPseudonymous {
		t.Fatalf("mode = %q (%v); want the deployment default pseudonymous", mode, err)
	}
}
