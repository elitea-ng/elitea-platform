package auditexport

// The administrator sinks (ADR-0058 E4.3a, issue 2390) against a real
// PostgreSQL: secrets sealed and never returned, the AAD binding, one audit
// event per change, platform.sink_changed on create, the identity-mode guard
// under a pseudonymous default, delete cascading the positions and secrets,
// and the operator switch. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// syncBuffer is a log buffer several goroutines write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// sinkStoreHarness is a migrated database, the sink service over it, and
// the captured log of everything the service and the export did.
type sinkStoreHarness struct {
	pool    *pgxpool.Pool
	svc     *SinkService
	admin   *recordingRecorder
	sealer  *SinkSecretSealer
	log     *syncBuffer
	logger  *slog.Logger
	enabled bool
	targets []AllowedTarget
	user    objectids.UserID
}

func newSinkStoreHarness(t *testing.T, permissions PermissionChecker) *sinkStoreHarness {
	t.Helper()
	h := &sinkStoreHarness{pool: newExportPool(t), admin: &recordingRecorder{}, log: &syncBuffer{}, enabled: true,
		targets: []AllowedTarget{{Host: "127.0.0.1"}, {Host: "siem.acme.example"}}}
	h.logger = slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sealer, err := NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x42)))
	if err != nil {
		t.Fatal(err)
	}
	h.sealer = sealer
	identity := mustIdentityService(t, IdentityService{DB: h.pool, Permissions: permissions, AdminAudit: h.admin,
		Keys: SealedPseudonymKeyStore{Sealer: sealer}})
	h.svc, err = NewSinkService(SinkService{DB: h.pool, Sealer: sealer, Identity: identity,
		Enabled: func() bool { return h.enabled },
		Targets: func() TargetPolicy { return TargetPolicy{Targets: h.targets} }})
	if err != nil {
		t.Fatal(err)
	}
	h.user = identityUser(t, h.pool, fmt.Sprintf("sink.admin.%d@example.test", time.Now().UnixNano()))
	return h
}

func (h *sinkStoreHarness) actor() SinkActor { return SinkActor{UserID: h.user} }

// webhookInput is an administrator webhook sink. A loopback receiver
// (exporttest) is named in the sink's own egress allowlist, as an operator
// names a private receiver.
func webhookInput(name, target string) SinkInput {
	in := SinkInput{Name: name, Type: SinkTypeWebhook, Target: target,
		Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(registryHMACDocument())}}
	if strings.HasPrefix(target, "http://127.0.0.1:") {
		in.Options = map[string]any{OptionEgressAllowlist: []any{"127.0.0.1"}}
	}
	return in
}

// bootConfig reads the export configuration from values and an allowlist
// file that names the test SIEM host. The allowlist file takes host names
// only, so the loopback receiver's entry is added after the read.
func (h *sinkStoreHarness) bootConfig(t *testing.T, values map[string]string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allowed-targets.json")
	if err := os.WriteFile(path, []byte(`{"targets":[{"host":"siem.acme.example"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	values[EnvAllowedTargetsFile] = path
	cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := values[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowedTargets = append(cfg.AllowedTargets, AllowedTarget{Host: "127.0.0.1"})
	return cfg
}

// registryHMACDocument signs with registryKey, which the receivers verify.
func registryHMACDocument() []byte {
	return fmt.Appendf(nil, `{"keys":[{"id":%q,"secret":%q,"created":%q}]}`,
		registryKey.ID, registryKey.Secret, registryKey.Created.Format(time.RFC3339))
}

// sinkEvents answers the security audit events of a sink, in order.
func sinkEvents(t *testing.T, pool *pgxpool.Pool, sinkID string) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event FROM elitea_runtime.security_audit_outbox
 WHERE event->'data'->>'resource_id' = $1 ORDER BY seq`, sinkID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var e map[string]any
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func eventData(e map[string]any) map[string]any { d, _ := e["data"].(map[string]any); return d }

func eventAction(e map[string]any) string { s, _ := eventData(e)["action"].(string); return s }

func eventReasons(e map[string]any) []string {
	raw, _ := eventData(e)["reasons"].([]any)
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		if s, ok := r.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// tableText is every byte of the sink tables and the audit trail, as text.
func tableText(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var text string
	if err := pool.QueryRow(context.Background(), `
SELECT coalesce((SELECT string_agg(s::text, ' ') FROM elitea_runtime.audit_export_sinks s), '') || ' ' ||
       coalesce((SELECT string_agg(s::text || ' ' || encode(s.ciphertext, 'escape'), ' ') FROM elitea_runtime.audit_export_sink_secrets s), '') || ' ' ||
       coalesce((SELECT string_agg(o.event::text, ' ') FROM elitea_runtime.security_audit_outbox o), '') || ' ' ||
       coalesce((SELECT string_agg(l.canonical::text, ' ') FROM elitea_runtime.security_signals l), '')`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

// A secret of each kind is sealed: the stored column is ciphertext, and no
// read, list, error, audit event, admin audit row or log line carries it.
// A ciphertext copied to another sink or another name does not open.
func TestSinkStoreSecretsAreSealedAndNeverReturned(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	pseudonym := fmt.Sprintf(`{"keys":[{"id":"pk-1","secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, "pseudonym-secret-of-the-store-test-0123456789")
	hook, err := h.svc.Create(ctx, SinkInput{Name: "admin_hook", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
		IdentityMode: IdentityPseudonymous,
		Secrets: map[string]SinkSecret{
			SecretHMACKeys:     NewSinkSecret(testHMACDocument()),
			SecretPseudonymKey: NewSinkSecret([]byte(pseudonym)),
		}}, h.actor())
	if err != nil {
		t.Fatalf("create the webhook sink: %v", err)
	}
	otlp, err := h.svc.Create(ctx, SinkInput{Name: "admin_otlp", Type: SinkTypeOTLP, Target: "https://siem.acme.example",
		Secrets: map[string]SinkSecret{SecretOTLPHeaders: NewSinkSecret(testOTLPHeaders())}}, h.actor())
	if err != nil {
		t.Fatalf("create the OTLP sink: %v", err)
	}
	// Every read path: Get, List, and their JSON encoding.
	got, err := h.svc.Get(ctx, hook.ID)
	if err != nil {
		t.Fatal(err)
	}
	list, err := h.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal([]any{hook, otlp, got, list})
	secrets := []string{testSigningSecret, testHeaderValue, "pseudonym-secret-of-the-store-test-0123456789"}
	check := func(where, text string) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Fatalf("%s carries a secret value", where)
			}
		}
	}
	check("a read", string(encoded)+fmt.Sprintf("%+v %+v", got, list))
	// The read model lists every secret the sink type takes: exactly the
	// stored ones are set, every other one is listed unset.
	stored := []string{SecretHMACKeys, SecretPseudonymKey}
	listed := make([]string, 0, len(got.Secrets))
	for _, s := range got.Secrets {
		listed = append(listed, s.Name)
		want := slices.Contains(stored, s.Name)
		if s.Set != want || (s.UpdatedAt != nil) != want {
			t.Fatalf("the read model's secret %+v: set should be %v", s, want)
		}
	}
	if !slices.Equal(listed, SealedSecretNames(SinkTypeWebhook)) {
		t.Fatalf("the read model lists %v, want every secret of the type %v", listed, SealedSecretNames(SinkTypeWebhook))
	}
	// The stored column is ciphertext, and nothing else in the tables, the
	// audit trail or the ledger holds the plaintext.
	check("the tables", tableText(t, h.pool))
	var sealed [][]byte
	rows, err := h.pool.Query(ctx, `SELECT ciphertext FROM elitea_runtime.audit_export_sink_secrets`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c []byte
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		sealed = append(sealed, c)
	}
	rows.Close()
	if len(sealed) != 3 {
		t.Fatalf("%d sealed rows, want 3 (hmac_keys, pseudonym_key, otlp_headers)", len(sealed))
	}
	for _, c := range sealed {
		for _, s := range secrets {
			if bytes.Contains(c, []byte(s)) {
				t.Fatal("a stored ciphertext holds the plaintext")
			}
		}
	}
	// The AAD: a ciphertext copied to another sink or another name does not
	// open, and the build that reads it refuses (the sink waits).
	if _, err := h.pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sink_secrets AS dst SET ciphertext = src.ciphertext
  FROM elitea_runtime.audit_export_sink_secrets AS src
 WHERE src.sink_id = $1::uuid AND src.name = 'hmac_keys' AND dst.sink_id = $2::uuid AND dst.name = 'otlp_headers'`, hook.ID, otlp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := (SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}).OpenSinkSecrets(ctx, otlp.ID); !errors.Is(err, ErrSinkSecretIntegrity) {
		t.Fatalf("a ciphertext of another sink and name opened: %v", err)
	}
	if _, err := h.pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sink_secrets AS dst SET ciphertext = src.ciphertext
  FROM elitea_runtime.audit_export_sink_secrets AS src
 WHERE src.sink_id = $1::uuid AND src.name = 'hmac_keys' AND dst.sink_id = $1::uuid AND dst.name = 'pseudonym_key'`, hook.ID); err != nil {
		t.Fatal(err)
	}
	_, err = (SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}).OpenSinkSecrets(ctx, hook.ID)
	if !errors.Is(err, ErrSinkSecretIntegrity) {
		t.Fatalf("a ciphertext of another name of the same sink opened: %v", err)
	}
	check("the integrity error", err.Error())
	// Every failing path: a refused create, update and an unknown sink.
	for _, failing := range []error{
		func() error {
			_, err := h.svc.Create(ctx, SinkInput{Name: "admin_bad", Type: SinkTypeWebhook, Target: "https://evil.example/in",
				Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, h.actor())
			return err
		}(),
		func() error {
			_, err := h.svc.Update(ctx, otlp.ID, SinkPatch{Secrets: map[string]SinkSecret{SecretOTLPHeaders: NewSinkSecret([]byte(testHeaderValue))}}, h.actor())
			return err
		}(),
		func() error {
			_, err := h.svc.Update(ctx, otlp.ID, SinkPatch{Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, h.actor())
			return err
		}(),
	} {
		if failing == nil {
			t.Fatal("a failing path succeeded")
		}
		check("an error", failing.Error()+fmt.Sprintf("%+v", failing))
	}
	// The export's build of the broken sink logs only names.
	f := &SinkFactory{Secrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}, Logger: h.logger,
		Targets: func() TargetPolicy { return TargetPolicy{Targets: h.targets} }, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	records, err := (PostgresSinkSource{DB: h.pool, Origins: ServedOrigins(true)}).EnabledSinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range f.For(ctx, records) {
		_ = s.Send(ctx, testEvents(1, 1))
	}
	check("the log", h.log.String())
	var adminRows []string
	for _, e := range h.admin.events {
		adminRows = append(adminRows, e.Action)
	}
	check("the admin audit rows", strings.Join(adminRows, " "))
}

// Each change writes one security audit event in its transaction, with the
// changed field names and never a value; a secret change writes one more;
// creating a sink raises platform.sink_changed (high, change sink_created)
// in the same transaction; a refused write writes nothing.
func TestSinkStoreEveryChangeIsAudited(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	created, err := h.svc.Create(ctx, webhookInput("admin_siem", "https://siem.acme.example/in"), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if created.Origin != SinkOriginAdministrator || created.IdentityMode != IdentityIdentified || created.CreatedBy == nil || *created.CreatedBy != h.user {
		t.Fatalf("the created record %+v", created)
	}
	events := sinkEvents(t, h.pool, created.ID)
	if len(events) != 2 || eventAction(events[0]) != ActionSinkCreated || eventAction(events[1]) != ActionSinkSecretChanged {
		t.Fatalf("create events %v, want created and secret_changed", events)
	}
	if r := eventReasons(events[0]); !slices.Contains(r, "field:target") || !slices.Contains(r, "origin:administrator") ||
		!slices.Contains(r, "sink_widened:"+SinkChangeCreated) {
		t.Fatalf("the create event's reasons %v", r)
	}
	if r := eventReasons(events[1]); !slices.Contains(r, "secret:"+SecretHMACKeys) || !slices.Contains(r, "secret_set:"+SecretHMACKeys) {
		t.Fatalf("the secret event's reasons %v", r)
	}
	raised := signaltest.SignalsOf(t, h.pool, securitysignal.TypeSinkChanged)
	if len(raised) != 1 || raised[0].Severity != securitysignal.SeverityHigh {
		t.Fatalf("platform.sink_changed after the create: %+v", raised)
	}
	if change, _ := raised[0].Label(securitysignal.LabelChange); change != SinkChangeCreated {
		t.Fatalf("change label %q, want %s", change, SinkChangeCreated)
	}
	if !securitysignal.IsFloorType(securitysignal.TypeSinkChanged) {
		t.Fatal("platform.sink_changed is not a floor type")
	}

	// A target change: one update event, a widening signal; the version moves.
	updated, err := h.svc.Update(ctx, created.ID, SinkPatch{Target: ptr("https://siem.acme.example/v2")}, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version <= created.Version || updated.UpdatedBy == nil || *updated.UpdatedBy != h.user {
		t.Fatalf("the update did not move the version or name the actor: %+v", updated)
	}
	events = sinkEvents(t, h.pool, created.ID)
	if len(events) != 3 || eventAction(events[2]) != ActionSinkUpdated || !slices.Contains(eventReasons(events[2]), "field:target") {
		t.Fatalf("events after a target change %v", events)
	}
	// The ledger folds a second platform.sink_changed of the same actor in
	// its coalescing window (E0.5a); the event carries the widening mark the
	// signal derives from.
	if !slices.Contains(eventReasons(events[2]), "sink_widened:"+SinkChangeTargetChanged) {
		t.Fatalf("the target change is not marked as widening: %v", eventReasons(events[2]))
	}
	// A narrowing filter change: one update event, platform.control_disabled.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Filter: &FilterPatch{MinSeverity: ptr("high")}}, h.actor()); err != nil {
		t.Fatal(err)
	}
	events = sinkEvents(t, h.pool, created.ID)
	if len(events) != 4 || !slices.ContainsFunc(eventReasons(events[3]), func(r string) bool { return strings.HasPrefix(r, "control_disabled:") }) {
		t.Fatalf("the narrowing filter is not marked as a weakening: %v", events)
	}
	if n := len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeControlDisabled)); n != 1 {
		t.Fatalf("%d platform.control_disabled after a narrowing filter, want 1", n)
	}
	// A secret replaced: one secret event, the version moves (the relay
	// rebuilds with the new key), no field event.
	before, _ := h.svc.Get(ctx, created.ID)
	rotated, err := h.svc.Update(ctx, created.ID, SinkPatch{Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Version <= before.Version {
		t.Fatal("a secret change did not move the version")
	}
	events = sinkEvents(t, h.pool, created.ID)
	if len(events) != 5 || eventAction(events[4]) != ActionSinkSecretChanged {
		t.Fatalf("events after a secret change %v", events)
	}
	// A patch that changes nothing writes nothing.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Target: ptr("https://siem.acme.example/v2")}, h.actor()); err != nil {
		t.Fatal(err)
	}
	if n := len(sinkEvents(t, h.pool, created.ID)); n != 5 {
		t.Fatalf("a no-op update wrote an event (%d)", n)
	}
	// A refused update writes nothing.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Target: ptr("https://evil.example/in")}, h.actor()); !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("a target off the list: %v", err)
	}
	if n := len(sinkEvents(t, h.pool, created.ID)); n != 5 {
		t.Fatalf("a refused update wrote an event (%d)", n)
	}
	// An operator record is not changed here.
	var operatorID string
	if err := h.pool.QueryRow(ctx, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('siem_eu', 'webhook', 'operator') RETURNING id::text`).Scan(&operatorID); err != nil {
		t.Fatal(err)
	}
	var refusal *SinkError
	if _, err := h.svc.Update(ctx, operatorID, SinkPatch{Enabled: ptr(false)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNotAdministrator {
		t.Fatalf("an update of an operator sink: %v", err)
	}
	if err := h.svc.Delete(ctx, operatorID, h.actor(), ""); !errors.As(err, &refusal) || refusal.Code != SinkErrNotAdministrator {
		t.Fatalf("a delete of an operator sink: %v", err)
	}
	// A name of another origin is taken.
	if _, err := h.svc.Create(ctx, webhookInput("siem_eu", "https://siem.acme.example/in"), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNameTaken {
		t.Fatalf("a create under an operator record's name: %v", err)
	}
	// A delete: one event, platform.control_disabled (sink_disabled).
	narrowed := len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeControlDisabled))
	if err := h.svc.Delete(ctx, created.ID, h.actor(), "replaced by the new SIEM"); err != nil {
		t.Fatal(err)
	}
	events = sinkEvents(t, h.pool, created.ID)
	if len(events) != 6 || eventAction(events[5]) != ActionSinkDeleted || !slices.Contains(eventReasons(events[5]), "reason_stated") {
		t.Fatalf("events after the delete %v", events)
	}
	if n := len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeControlDisabled)); n != narrowed+1 {
		t.Fatalf("the delete raised %d platform.control_disabled, want 1", n-narrowed)
	}
	// The reason is in the admin audit row only.
	last := h.admin.events[len(h.admin.events)-1]
	if !strings.Contains(last.Action, "replaced by the new SIEM") || strings.Contains(tableText(t, h.pool), "replaced by the new SIEM") {
		t.Fatalf("the reason: admin row %q", last.Action)
	}
}

// Under a pseudonymous deployment default an administrator sink is created
// pseudonymous; creating or updating one to identified needs
// security.signals.reidentify and a reason, and a refusal writes nothing.
// Under the identified default a sink is created identified. The two
// environment sinks stay identified under both defaults.
func TestSinkStoreIdentityModeGuard(t *testing.T) {
	signaltest.Install(t)
	holder := objectids.UserID{}
	perms := permissionFunc(func(userID objectids.UserID, permission string) bool {
		return userID == holder && permission == securitysignal.PermissionReidentify
	})
	h := newSinkStoreHarness(t, perms)
	ctx := context.Background()
	if mode, err := DefaultIdentityMode(SinkOriginOperator, "otlp", IdentityIdentified, ""); err != nil || mode != IdentityIdentified {
		t.Fatalf("the otlp environment sink under the identified default: %s %v", mode, err)
	}
	first, err := h.svc.Create(ctx, webhookInput("admin_default", "https://siem.acme.example/in"), h.actor())
	if err != nil || first.IdentityMode != IdentityIdentified {
		t.Fatalf("a sink under the identified default: %+v %v", first, err)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('security_signals', 'default_identity_mode', '"pseudonymous"'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
	for _, name := range EnvironmentSinkNames {
		if mode, _ := DefaultIdentityMode(SinkOriginOperator, name, IdentityPseudonymous, ""); mode != IdentityIdentified {
			t.Fatalf("the %s environment sink under the pseudonymous default is %s", name, mode)
		}
	}
	pseudo, err := h.svc.Create(ctx, webhookInput("admin_pseudo", "https://siem.acme.example/in"), h.actor())
	if err != nil || pseudo.IdentityMode != IdentityPseudonymous {
		t.Fatalf("a sink under the pseudonymous default: %+v %v", pseudo, err)
	}
	// A pseudonymous sink got a sealed pseudonym key of its own.
	if !slices.ContainsFunc(pseudo.Secrets, func(s SecretStatus) bool { return s.Name == SecretPseudonymKey && s.Set }) {
		t.Fatalf("a pseudonymous sink has no sealed pseudonym key: %+v", pseudo.Secrets)
	}
	count := func() (sinks, events, signals int) {
		t.Helper()
		_ = h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE origin = 'administrator'`).Scan(&sinks)
		_ = h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event->'data'->>'resource_type' = 'audit_export_sink'`).Scan(&events)
		return sinks, events, len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeSinkChanged))
	}
	s0, e0, g0 := count()
	identified := webhookInput("admin_named", "https://siem.acme.example/in")
	identified.IdentityMode = IdentityIdentified
	var refusal *SinkError
	for name, c := range map[string]struct {
		reason string
		code   string
	}{
		"without the permission": {"incident 4711", SinkErrReidentifyForbidden},
		"without a reason":       {"", SinkErrReidentifyNeedsReason},
	} {
		in := identified
		in.Reason = c.reason
		actor := h.actor()
		if c.code == SinkErrReidentifyNeedsReason {
			holder = h.user
		}
		_, err := h.svc.Create(ctx, in, actor)
		holder = objectids.UserID{}
		if !errors.As(err, &refusal) || refusal.Code != c.code {
			t.Fatalf("create %s: %v, want %s", name, err, c.code)
		}
		if s, e, g := count(); s != s0 || e != e0 || g != g0 {
			t.Fatalf("create %s wrote: sinks %d->%d, events %d->%d, signals %d->%d", name, s0, s, e0, e, g0, g)
		}
		if _, err := h.svc.Update(ctx, pseudo.ID, SinkPatch{IdentityMode: ptr(IdentityIdentified), Reason: c.reason}, actor); !errors.As(err, &refusal) || refusal.Code != c.code {
			t.Fatalf("update %s: %v", name, err)
		}
		if s, e, g := count(); s != s0 || e != e0 || g != g0 {
			t.Fatalf("update %s wrote something", name)
		}
	}
	holder = h.user
	identified.Reason = "incident 4711 needs the accounts"
	named, err := h.svc.Create(ctx, identified, h.actor())
	if err != nil || named.IdentityMode != IdentityIdentified {
		t.Fatalf("an allowed identified sink: %+v %v", named, err)
	}
	// The widening marks of the sink's events (the ledger folds repeats of
	// one actor in its window, E0.5a).
	changes := []string{}
	for _, e := range sinkEvents(t, h.pool, named.ID) {
		for _, r := range eventReasons(e) {
			if c, ok := strings.CutPrefix(r, "sink_widened:"); ok {
				changes = append(changes, c)
			}
		}
	}
	slices.Sort(changes)
	if !slices.Equal(changes, []string{SinkChangeIdentityIdentified, SinkChangeCreated}) {
		t.Fatalf("an identified create raised %v, want sink_created and identity_mode_identified", changes)
	}
	if !slices.ContainsFunc(h.admin.events, func(e audit.Event) bool { return strings.Contains(e.Action, "incident 4711 needs the accounts") }) {
		t.Fatal("the admin audit rows do not hold the reason")
	}
	// Rotating the pseudonym key of an administrator sink generates a new
	// sealed key and pins it.
	rotated, err := h.svc.Identity.RotatePseudonymKey(ctx, pseudo.ID, IdentityActor{UserID: h.user}, "suspected leak")
	if err != nil || rotated.KeyID == "" {
		t.Fatalf("rotate: %+v %v", rotated, err)
	}
	opened, err := (SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}).OpenSinkSecrets(ctx, pseudo.ID)
	if err != nil {
		t.Fatal(err)
	}
	source, err := sealedPseudonymKeys(pseudo.Name, opened[SecretPseudonymKey])
	if err != nil {
		t.Fatal(err)
	}
	held, _ := source.PseudonymKeys(pseudo.Name)
	if len(held) != 2 || !slices.ContainsFunc(held, func(k keys.SymmetricKey) bool { return k.ID == rotated.KeyID }) {
		t.Fatalf("the rotated document holds %d keys, want the old and the new", len(held))
	}
}

// permissionFunc is a PermissionChecker over a function.
type permissionFunc func(userID objectids.UserID, permission string) bool

func (f permissionFunc) HasPermission(_ context.Context, userID objectids.UserID, permission string) (bool, error) {
	return f(userID, permission), nil
}

// Deleting a sink deletes the row first: its positions, checkpoints and
// secrets cascade in the same transaction, so no retention sweep waits on
// it (the run step retention's and the admin audit sweeper's position read,
// as E11.2a asserts it).
func TestSinkStoreDeleteCascadesAndReleasesRetention(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	created, err := h.svc.Create(ctx, webhookInput("admin_siem", receiver.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	relay := h.adminRelay(t)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	ids := insertAudit(t, h.pool, 2, 0)
	drainFor(t, relay, eventIDs(ids), receiver)
	if _, ok := sinkPosition(t, h.pool, "admin_siem"); !ok {
		t.Fatal("the administrator sink has no position")
	}
	// Hold the position back so it would hold retention: a row it has not
	// received.
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_cursors SET last_txid = 0, last_id = 0
 WHERE sink_id = $1::uuid`, created.ID); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := h.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id AND k.enabled
 WHERE c.stream = 'admin_audit'`).Scan(&held); err != nil || held == 0 {
		t.Fatalf("the enabled position the sweeper reads: %d %v", held, err)
	}
	relay.Close()
	if err := h.svc.Delete(ctx, created.ID, h.actor(), ""); err != nil {
		t.Fatal(err)
	}
	var rows, cursors, secrets, checkpoints int
	if err := h.pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid),
       (SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE sink_id = $1::uuid),
       (SELECT count(*) FROM elitea_runtime.audit_export_sink_secrets WHERE sink_id = $1::uuid),
       (SELECT count(*) FROM elitea_runtime.audit_export_checkpoints WHERE sink_id = $1::uuid)`, created.ID).
		Scan(&rows, &cursors, &secrets, &checkpoints); err != nil {
		t.Fatal(err)
	}
	if rows+cursors+secrets+checkpoints != 0 {
		t.Fatalf("after the delete: %d rows, %d positions, %d secrets, %d checkpoints; want none", rows, cursors, secrets, checkpoints)
	}
	// The admin audit sweeper's position read (auditretention) finds no
	// position to wait for; the run step retention's export check too.
	var slowest int
	if err := h.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_cursors AS c
  JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
 WHERE c.stream = 'admin_audit'`).Scan(&slowest); err != nil || slowest != 0 {
		t.Fatalf("a retention sweep still waits on %d positions (%v)", slowest, err)
	}
}

// adminRelay boots the export over the harness's database with
// administrator sinks served, and answers its admin_audit relay.
func (h *sinkStoreHarness) adminRelay(t *testing.T) *AuditEventsRelay {
	t.Helper()
	values := map[string]string{EnvAuditEvents: "true", EnvRunSteps: "false", EnvSecuritySignals: "false",
		EnvAdministratorSinksEnabled: fmt.Sprint(h.enabled)}
	cfg := h.bootConfig(t, values)
	if !cfg.Enabled() {
		t.Fatal("an export with only administrator sinks is not enabled")
	}
	svc, err := Build(context.Background(), cfg, Deps{DB: h.pool, Logger: h.logger,
		SinkSecrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}})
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
	return relays[0]
}

// The operator switch: with it off a create and an update are refused
// with administrator_sinks_disabled, an existing administrator sink is not
// delivered, and the read model says so; turned on again, the sink receives
// what was written while it was off.
func TestSinkStoreOperatorSwitch(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	created, err := h.svc.Create(ctx, webhookInput("admin_siem", receiver.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	relay := h.adminRelay(t)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	live := insertAudit(t, h.pool, 1, 0)
	drainFor(t, relay, eventIDs(live), receiver)
	relay.Close()

	h.enabled = false
	var refusal *SinkError
	if _, err := h.svc.Create(ctx, webhookInput("admin_other", receiver.URL()), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrAdministratorSinksDisabled {
		t.Fatalf("a create with the switch off: %v", err)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(false)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrAdministratorSinksDisabled {
		t.Fatalf("an update with the switch off: %v", err)
	}
	if got, err := h.svc.Get(ctx, created.ID); err != nil || got.Delivery != SinkDeliveryAdministratorSinksDisabled {
		t.Fatalf("the read model with the switch off: %q %v", got.Delivery, err)
	}
	// An operator sink keeps the export running; the administrator sink
	// receives nothing.
	operator := exporttest.NewWebhookReceiver(t, registryKey)
	secrets := t.TempDir()
	keysPath := secrets + "/keys.json"
	if err := os.WriteFile(keysPath, registryHMACDocument(), 0o600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{EnvAuditEvents: "true", EnvRunSteps: "false", EnvSecuritySignals: "false",
		EnvAdministratorSinksEnabled: "false", EnvWebhookURL: operator.URL(), EnvWebhookKeysFile: keysPath, EnvEgressAllowlist: "127.0.0.1"}
	cfg := h.bootConfig(t, values)
	svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.logger, SinkSecrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	off := relays[0]
	t.Cleanup(off.Close)
	if _, err := off.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	during := insertAudit(t, h.pool, 2, 0)
	drainFor(t, off, eventIDs(during), operator)
	for _, id := range eventIDs(during) {
		if receiver.Delivered(id) != 0 {
			t.Fatalf("the administrator sink received %s with the switch off", id)
		}
	}
	off.Close()
	_ = svc.Close(ctx)

	// On again: the sink resumes from its own position.
	h.enabled = true
	on := h.adminRelay(t)
	drainFor(t, on, eventIDs(during), receiver)
}

// An administrator webhook with authMode static_header_hmac sends its
// sealed static headers and its signature, and its header value satisfies
// an allowlist entry that pins the credential's fingerprint (E4.2 #3520):
// the service checks it at save, the export before every send. A header
// that is not approved is refused at save and writes nothing. The value is
// in no read, table or log.
func TestSinkStoreSealedStaticHeadersAreSentAndPinned(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	const apiKey = "intake-api-key-of-the-store-test-7f3a"
	pinned := AllowedTarget{Host: "127.0.0.1", CredentialFingerprints: []string{CredentialFingerprint(policyKey, []byte(apiKey))}}
	h.targets = []AllowedTarget{pinned}
	h.svc.Targets = func() TargetPolicy { return TargetPolicy{Targets: h.targets, Keys: staticKeys{policyKey}} }
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	receiver.RequireHeader("X-Api-Key", apiKey)
	headers := func(v string) SinkSecret { return NewSinkSecret(fmt.Appendf(nil, `{"X-Api-Key":%q}`, v)) }

	in := webhookInput("admin_intake", receiver.URL())
	in.AuthMode = AuthModeStaticHeaderHMAC
	// Without the headers the mode is not complete.
	var refusal *SinkError
	if _, err := h.svc.Create(ctx, in, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretRequired {
		t.Fatalf("a static_header_hmac sink without static_headers: %v", err)
	}
	// A header that CheckStaticHeaders refuses (a reserved name).
	in.Secrets[SecretStaticHeaders] = NewSinkSecret([]byte(`{"Content-Type":"intake-api-key-0001"}`))
	if _, err := h.svc.Create(ctx, in, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretInvalid {
		t.Fatalf("a reserved static header name: %v", err)
	}
	// A value the allowlist entry does not pin.
	in.Secrets[SecretStaticHeaders] = headers("intake-api-key-not-approved-0001")
	if _, err := h.svc.Create(ctx, in, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrCredentialNotApproved {
		t.Fatalf("an unapproved static header: %v", err)
	}
	if n := len(sinkEventsOfType(t, h.pool)); n != 0 {
		t.Fatalf("refused creates wrote %d events", n)
	}
	in.Secrets[SecretStaticHeaders] = headers(apiKey)
	created, err := h.svc.Create(ctx, in, h.actor())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// The export: the sink sends the header and the signature, and passes
	// the fingerprint check before every send.
	cfg := h.bootConfig(t, map[string]string{EnvAuditEvents: "true", EnvRunSteps: "false", EnvSecuritySignals: "false"})
	cfg.AllowedTargets = []AllowedTarget{pinned}
	svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.logger, DigestKeys: staticKeys{policyKey},
		SinkSecrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	relay := relays[0]
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	ids := insertAudit(t, h.pool, 2, 0)
	drainFor(t, relay, eventIDs(ids), receiver)
	sent := receiver.Headers()
	if len(sent) == 0 {
		t.Fatal("the receiver got no request")
	}
	for _, header := range sent {
		if header.Get("X-Api-Key") != apiKey {
			t.Fatal("a request did not carry the sealed static header")
		}
		if header.Get(HeaderSignature) == "" {
			t.Fatal("a static_header_hmac sink sent a request with no signature")
		}
	}
	// Switching to static_header keeps the headers and drops the signing
	// keys from the credentials; a clear of the headers is then refused.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{AuthMode: ptr(AuthModeStaticHeader)}, h.actor()); err != nil {
		t.Fatalf("switch to static_header: %v", err)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{ClearSecrets: []string{SecretStaticHeaders}}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretRequired {
		t.Fatalf("a clear of the headers the mode reads: %v", err)
	}
	// A switch to hmac against the pinned entry: the signing secret is not
	// approved, so the save is refused.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{AuthMode: ptr(AuthModeHMAC)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrCredentialNotApproved {
		t.Fatalf("a switch to hmac under a pinned entry: %v", err)
	}
	got, err := h.svc.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(got)
	for where, text := range map[string]string{"a read": string(encoded) + fmt.Sprintf("%+v", got), "the tables": tableText(t, h.pool), "the log": h.log.String()} {
		if strings.Contains(text, apiKey) {
			t.Fatalf("%s carries the static header value", where)
		}
	}
}

// sinkEventsOfType counts the sink events of the outbox.
func sinkEventsOfType(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT event->'data'->>'action' FROM elitea_runtime.security_audit_outbox
 WHERE event->'data'->>'resource_type' = 'audit_export_sink'`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A narrowing update still works where a widening one is refused: a sink
// whose target left the allowlist can be disabled, and a sink can be
// disabled while the vault master key is not held (the required-secret
// check reads which secrets are stored). A widening update of such a sink
// is still refused.
func TestSinkStoreNarrowingUpdatesNeedNeitherTheListNorTheKey(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	created, err := h.svc.Create(ctx, webhookInput("admin_siem", "https://siem.acme.example/in"), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	// The target leaves the list.
	h.targets = []AllowedTarget{{Host: "other.acme.example"}}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Filter: &FilterPatch{MinSeverity: ptr("high")}}, h.actor()); err != nil {
		t.Fatalf("a tighter filter of a sink off the list: %v", err)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(false)}, h.actor()); err != nil {
		t.Fatalf("a disable of a sink off the list: %v", err)
	}
	var refusal *SinkError
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(true)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrTargetNotAllowed {
		t.Fatalf("an enable of a sink off the list: %v", err)
	}
	h.targets = []AllowedTarget{{Host: "siem.acme.example"}}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(true)}, h.actor()); err != nil {
		t.Fatalf("an enable back on the list: %v", err)
	}
	// The key ring goes.
	h.svc.Sealer = nil
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(false)}, h.actor()); err != nil {
		t.Fatalf("a disable without the vault master key: %v", err)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{AuthMode: ptr(AuthModeStaticHeader), Enabled: ptr(true)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretRequired {
		t.Fatalf("a switch to a mode whose secret is not stored, without the key: %v", err)
	}
}

// Replacing the sealed pseudonym key releases the key id an earlier
// rotation pinned, so the sink uses its new document and does not stall on
// a key it no longer holds. Rotating a pseudonymous sink that holds no key
// generates one and does not panic.
func TestSinkStorePseudonymKeyReplacementReleasesThePin(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	in := webhookInput("admin_pseudo", "https://siem.acme.example/in")
	in.IdentityMode = IdentityPseudonymous
	created, err := h.svc.Create(ctx, in, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := h.svc.Identity.RotatePseudonymKey(ctx, created.ID, IdentityActor{UserID: h.user}, "scheduled")
	if err != nil || rotated.KeyID == "" {
		t.Fatalf("rotate: %+v %v", rotated, err)
	}
	if got, _ := h.svc.Get(ctx, created.ID); got.PseudonymKeyID != rotated.KeyID {
		t.Fatalf("the rotation did not pin its key: %q", got.PseudonymKeyID)
	}
	document := []byte(`{"keys":[{"id":"pk-replaced","secret":"replacement-pseudonym-secret-0123456789abcdef","created":"2026-12-01T00:00:00Z"}]}`)
	replaced, err := h.svc.Update(ctx, created.ID, SinkPatch{Secrets: map[string]SinkSecret{SecretPseudonymKey: NewSinkSecret(document)}}, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if replaced.PseudonymKeyID != "" {
		t.Fatalf("a replaced key document keeps the pin %q", replaced.PseudonymKeyID)
	}
	// A pseudonymous sink with no stored key (made pseudonymous outside the
	// service): a rotation generates one.
	if _, err := h.pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_export_sink_secrets WHERE sink_id = $1::uuid AND name = 'pseudonym_key'`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET pseudonym_key_id = NULL WHERE id = $1::uuid`, created.ID); err != nil {
		t.Fatal(err)
	}
	again, err := h.svc.Identity.RotatePseudonymKey(ctx, created.ID, IdentityActor{UserID: h.user}, "first key")
	if err != nil || again.KeyID == "" {
		t.Fatalf("rotate a sink with no key: %+v %v", again, err)
	}
}

// An administrator sink may name the ocsf format (ADR-0058 E4.6): the
// record keeps it with no migration (0371 checks only the shape), its
// framing defaults to json_array, and the envelope framing, which names the
// elitea schema, is refused on create and on update.
func TestSinkStoreAcceptsTheOCSFFormat(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	in := webhookInput("admin_ocsf", "https://siem.acme.example/in")
	in.Format = FormatOCSF
	created, err := h.svc.Create(ctx, in, h.actor())
	if err != nil {
		t.Fatalf("create an ocsf sink: %v", err)
	}
	got, err := h.svc.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Format != FormatOCSF || got.Framing != FramingJSONArray {
		t.Fatalf("read back format %q framing %q, want ocsf json_array", got.Format, got.Framing)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Framing: ptr(FramingNDJSON)}, h.actor()); err != nil {
		t.Fatalf("ocsf in ndjson: %v", err)
	}
	var refusal *SinkError
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Framing: ptr(FramingEnvelope)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrInvalidDefinition {
		t.Fatalf("ocsf in the envelope framing: %v", err)
	}
	// An existing elitea sink (framing envelope by default) switched with
	// format alone takes ocsf's default framing.
	plain, err := h.svc.Create(ctx, webhookInput("admin_plain", "https://siem.acme.example/in"), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	switched, err := h.svc.Update(ctx, plain.ID, SinkPatch{Format: ptr(FormatOCSF)}, h.actor())
	if err != nil || switched.Format != FormatOCSF || switched.Framing != FramingJSONArray {
		t.Fatalf("a switch to ocsf with format alone: %+v %v", switched, err)
	}
	bad := webhookInput("admin_ocsf_env", "https://siem.acme.example/in")
	bad.Format, bad.Framing = FormatOCSF, FramingEnvelope
	if _, err := h.svc.Create(ctx, bad, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrInvalidDefinition {
		t.Fatalf("create ocsf in the envelope framing: %v", err)
	}
}

// A disable and an enable of an administrator sink go through the owner
// functions of shared 0392 (issue 3683): the disable after its event, which
// carries control_disabled:sink_disabled. The answer is the record as
// stored, read after the function.
func TestSinkStoreDisableAndEnableThroughTheOwnerFunctions(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	created, err := h.svc.Create(ctx, webhookInput("admin_switch", "https://siem.acme.example/in"), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	off := false
	disabled, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: &off, Reason: "rotation"}, h.actor())
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	var stored bool
	var storedAt time.Time
	if err := h.pool.QueryRow(ctx, `SELECT enabled, updated_at FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, created.ID).Scan(&stored, &storedAt); err != nil {
		t.Fatal(err)
	}
	if disabled.Enabled || stored || !disabled.UpdatedAt.Equal(storedAt) {
		t.Fatalf("after the disable: answered %v at %v, stored %v at %v; want disabled, as stored", disabled.Enabled, disabled.UpdatedAt, stored, storedAt)
	}
	events := sinkEvents(t, h.pool, created.ID)
	last := events[len(events)-1]
	if eventAction(last) != ActionSinkUpdated || !slices.Contains(eventReasons(last), "control_disabled:sink_disabled") {
		t.Fatalf("the disable's event: %s %v", eventAction(last), eventReasons(last))
	}
	on := true
	enabled, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: &on, Reason: "rotation done"}, h.actor())
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT enabled FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, created.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !enabled.Enabled || !stored {
		t.Fatalf("after the enable: answered %v, stored %v; want enabled", enabled.Enabled, stored)
	}
}

// A sink is named by its canonical GUID. The same GUID in upper case, a number
// and text that is not a GUID find no sink, as a GUID that no sink has does,
// and none of them is a server error.
func TestSinkStoreReadsASinkByItsCanonicalIDOnly(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	hook, err := h.svc.Create(ctx, SinkInput{Name: "admin_hook", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
		Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, h.actor())
	if err != nil {
		t.Fatalf("create the webhook sink: %v", err)
	}
	if got, err := h.svc.Get(ctx, hook.ID); err != nil || got.ID != hook.ID {
		t.Fatalf("Get(%q) = %v, %v", hook.ID, got.ID, err)
	}
	for _, spelling := range []string{strings.ToUpper(hook.ID), "7", "not-a-guid", hook.ID[:8]} {
		if _, err := h.svc.Get(ctx, spelling); !errors.Is(err, ErrSinkNotFound) {
			t.Fatalf("Get(%q) = %v, want not found", spelling, err)
		}
		if _, err := h.svc.Identity.Identity(ctx, spelling); !errors.Is(err, ErrSinkNotFound) {
			t.Fatalf("Identity(%q) = %v, want not found", spelling, err)
		}
	}
}
