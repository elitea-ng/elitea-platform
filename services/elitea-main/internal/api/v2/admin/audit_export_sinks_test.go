package admin_test

// The administrator export sink routes (ADR-0058 E4.3b, issue 2662) over a
// migrated PostgreSQL, the real sink services of E4.3a and the test SIEM
// receiver of E0.19 (exporttest): a secret is never returned, every change
// is audited, the test event reaches the receiver as platform.sink_test
// with no chain and no ledger row, every read shows the identity mode, the
// backfill refusals answer stable codes, and the routes answer 503 with no
// services. Requires ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The plaintext secrets of the tests: none may appear in any answer.
const (
	sinkHMACSecret    = "hmac-secret-of-the-route-test-0123456789"
	sinkHeaderValue   = "header-value-of-the-route-test-abcdef"
	sinkOTLPValue     = "otlp-header-value-of-the-route-test-xyz"
	sinkPseudonymText = "pseudonym-secret-of-the-route-test-0123456789"
	// sinkURLToken is a token in the target's query (a capability URL).
	sinkURLToken = "url-token-of-the-route-test-9876543210"
)

var sinkSigningKey = exporttest.SigningKey{ID: "route-1", Secret: []byte(sinkHMACSecret), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

func sinkHMACDocument() string {
	return fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, sinkSigningKey.ID, sinkHMACSecret)
}

type sinkRecorder struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *sinkRecorder) Record(_ context.Context, e audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *sinkRecorder) actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.events))
	for _, e := range r.events {
		out = append(out, e.Action)
	}
	return out
}

func newSinkRoutesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_sinkroutes_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = adminPool.Exec(ctx, "CREATE DATABASE "+quoted)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	config.MaxConns = 6
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database: %v", err)
		}
		adminPool.Close()
	})
	require.NoError(t, db.RunMigrations(ctx, pool))
	require.NoError(t, migrate.New(pool, migrations.Files).ApplyShared(ctx))
	return pool
}

// sinkRoutes is the routes over the real services, a session user and the
// captured admin audit.
type sinkRoutes struct {
	pool     *pgxpool.Pool
	router   chi.Router
	recorder *sinkRecorder
	enabled  bool
	now      time.Time
	user     int64
}

func newSinkRoutes(t *testing.T) *sinkRoutes {
	t.Helper()
	h := &sinkRoutes{pool: newSinkRoutesPool(t), recorder: &sinkRecorder{}, enabled: true, now: time.Now()}
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ('sink.routes@example.test', 'Sinks') RETURNING id`).Scan(&h.user))
	sealer, err := auditexport.NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x51)))
	require.NoError(t, err)
	identity, err := auditexport.NewIdentityService(auditexport.IdentityService{DB: h.pool, AdminAudit: h.recorder,
		Keys: auditexport.SealedPseudonymKeyStore{Sealer: sealer}})
	require.NoError(t, err)
	targets := func() auditexport.TargetPolicy {
		return auditexport.TargetPolicy{Targets: []auditexport.AllowedTarget{{Host: "127.0.0.1"}, {Host: "siem.acme.example"}}}
	}
	sinks, err := auditexport.NewSinkService(auditexport.SinkService{DB: h.pool, Sealer: sealer, Identity: identity,
		Targets: targets, Enabled: func() bool { return h.enabled }})
	require.NoError(t, err)
	maxAge := func() (time.Duration, error) { return 7 * 24 * time.Hour, nil }
	services := admin.AuditExportSinkServices{
		Sinks:     sinks,
		Backfills: &auditexport.BackfillService{DB: h.pool, AdminAudit: h.recorder, MaxAge: maxAge},
		Redrives: &auditexport.RedriveService{DB: h.pool, AdminAudit: h.recorder,
			Streams: func() []string { return []string{auditexport.StreamAdminAudit, auditexport.StreamSecurityAudit} }},
		Tester: &auditexport.SinkTester{DB: h.pool, AdminAudit: h.recorder, Now: func() time.Time { return h.now },
			Enabled: func() bool { return h.enabled },
			Factory: &auditexport.SinkFactory{Targets: targets, Secrets: auditexport.SealedSinkSecrets{DB: h.pool, Sealer: sealer}}},
		MaxAge: maxAge,
	}
	h.router = sinkRouter(admin.NewHandler(h.pool, admin.WithAuditExportSinks(services)), h.user)
	return h
}

func sinkRouter(handler *admin.Handler, user int64) chi.Router {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := fmt.Sprint(user)
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession})))
		})
	})
	router.Get(admin.AuditExportSinksPath, handler.AuditExportSinksList)
	router.Post(admin.AuditExportSinksPath, handler.AuditExportSinkCreate)
	router.Get(admin.AuditExportSinkPath, handler.AuditExportSinkGet)
	router.Put(admin.AuditExportSinkPath, handler.AuditExportSinkUpdate)
	router.Delete(admin.AuditExportSinkPath, handler.AuditExportSinkDelete)
	router.Post(admin.AuditExportSinkTestPath, handler.AuditExportSinkTest)
	router.Post(admin.AuditExportSinkBackfillPath, handler.AuditExportSinkBackfill)
	router.Post(admin.AuditExportSinkRedrivePath, handler.AuditExportSinkRedrive)
	router.Get(admin.AuditExportSettingsPath, handler.AuditExportSinkSettings)
	return router
}

// do serves one request and keeps every answer body for the secret scan.
func (h *sinkRoutes) do(t *testing.T, bodies *[]string, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	*bodies = append(*bodies, rec.Body.String())
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	}
	return rec.Code, out
}

func jsonString(v string) string { b, _ := json.Marshal(v); return string(b) }

// securityAuditActions answers the security audit actions about a sink.
func securityAuditActions(t *testing.T, pool *pgxpool.Pool, sinkID string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event->'data'->>'action' FROM elitea_runtime.security_audit_outbox
 WHERE event->'data'->>'resource_id' = $1 ORDER BY seq`, sinkID)
	require.NoError(t, err)
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return actions
}

// startSink gives the sink its positions, as the relay's first pass does.
func startSink(t *testing.T, pool *pgxpool.Pool, sinkID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
VALUES ('admin_audit', $1::uuid, '', 0, 0)`, sinkID)
	require.NoError(t, err)
}

// Every route with every secret kind: no answer carries a plaintext secret,
// every read carries identity_mode, each change has its audit events, the
// settings show the operator switch, and the delete removes the record.
func TestAuditExportSinkRoutesNeverReturnASecretAndAuditEveryChange(t *testing.T) {
	h := newSinkRoutes(t)
	var bodies []string
	pseudonym := fmt.Sprintf(`{"keys":[{"id":"pk-1","secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, sinkPseudonymText)
	code, hook := h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
	  "name":"corp_hook","type":"webhook","target":"https://siem.acme.example/in","auth_mode":"static_header_hmac",
	  "identity_mode":"pseudonymous","filter":{"min_severity":"high","projects":[7]},
	  "secrets":{"hmac_keys":%s,"static_headers":%s,"pseudonym_key":%s}}`,
		jsonString(sinkHMACDocument()), jsonString(`{"X-Api-Key":"`+sinkHeaderValue+`"}`), jsonString(pseudonym)))
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	hookID := hook["id"].(string)
	require.Equal(t, "pseudonymous", hook["identity_mode"])
	// A target that holds a token (a capability URL) is refused, and the
	// refusal does not echo it.
	code, _ = h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath,
		`{"name":"token_hook","type":"webhook","target":"https://siem.acme.example/in?token=`+sinkURLToken+`"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.ElementsMatch(t, []any{"hmac_keys", "pseudonym_key", "static_headers"}, hook["secrets_set"])

	code, otlp := h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
	  "name":"corp_otlp","type":"otlp","target":"https://siem.acme.example","secrets":{"otlp_headers":%s}}`,
		jsonString(`{"x-api-key":"`+sinkOTLPValue+`"}`)))
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	otlpID := otlp["id"].(string)
	require.Equal(t, "identified", otlp["identity_mode"])

	// Every read shows the identity mode.
	code, list := h.do(t, &bodies, http.MethodGet, admin.AuditExportSinksPath, "")
	require.Equal(t, http.StatusOK, code)
	for _, raw := range list["sinks"].([]any) {
		require.Contains(t, raw.(map[string]any), "identity_mode")
	}
	code, read := h.do(t, &bodies, http.MethodGet, "/audit_export/sinks/"+hookID, "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "pseudonymous", read["identity_mode"])

	// An update that replaces a secret and narrows the filter.
	code, updated := h.do(t, &bodies, http.MethodPut, "/audit_export/sinks/"+hookID, fmt.Sprintf(`{
	  "filter":{"min_severity":"medium"},"secrets":{"static_headers":%s},"reason":"rotate the intake key"}`,
		jsonString(`{"X-Api-Key":"`+sinkHeaderValue+`-2"}`)))
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.Equal(t, "pseudonymous", updated["identity_mode"])
	require.Equal(t, "medium", updated["filter"].(map[string]any)["min_severity"])
	// A field of the filter that the update did not send is kept.
	require.Equal(t, []any{float64(7)}, updated["filter"].(map[string]any)["projects"])

	// A refusal names the secret, never the value.
	code, refused := h.do(t, &bodies, http.MethodPut, "/audit_export/sinks/"+hookID,
		`{"secrets":{"static_headers":"{\"X-Api-Key\":\"`+sinkHeaderValue+`\",broken"}}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, auditexport.SinkErrSecretInvalid, refused["code"])

	// The backfill: refused without a reason, older than the bound, and
	// accepted once the sink has started.
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+otlpID+"/backfill",
		fmt.Sprintf(`{"from":%q,"reason":"  "}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, auditexport.BackfillReasonRequired, refused["code"])
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+otlpID+"/backfill",
		fmt.Sprintf(`{"from":%q,"reason":"incident 42"}`, time.Now().Add(-8*24*time.Hour).UTC().Format(time.RFC3339)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, auditexport.BackfillTooOld, refused["code"])
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+otlpID+"/backfill", `{"reason":"incident 42"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, admin.SinkErrInvalidRequest, refused["code"])
	startSink(t, h.pool, otlpID)
	code, moved := h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+otlpID+"/backfill",
		fmt.Sprintf(`{"from":%q,"reason":"incident 42"}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)))
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.Equal(t, otlpID, moved["sink_id"])

	// The settings show the operator switch.
	code, settings := h.do(t, &bodies, http.MethodGet, admin.AuditExportSettingsPath, "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, true, settings["administrator_sinks_enabled"])
	require.ElementsMatch(t, []any{"127.0.0.1", "siem.acme.example"}, settings["allowed_target_hosts"])
	h.enabled = false
	_, settings = h.do(t, &bodies, http.MethodGet, admin.AuditExportSettingsPath, "")
	require.Equal(t, false, settings["administrator_sinks_enabled"])
	code, refused = h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath,
		`{"name":"late","type":"otlp","target":"https://siem.acme.example","secrets":{"otlp_headers":"{\"a\":\"b\"}"}}`)
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, auditexport.SinkErrAdministratorSinksDisabled, refused["code"])
	_, read = h.do(t, &bodies, http.MethodGet, "/audit_export/sinks/"+otlpID, "")
	require.Equal(t, auditexport.SinkDeliveryAdministratorSinksDisabled, read["delivery"])
	// The switch off refuses a test too: no secret is opened, nothing is sent.
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+hookID+"/test", "")
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, auditexport.SinkErrAdministratorSinksDisabled, refused["code"])
	h.enabled = true

	// The delete.
	code, _ = h.do(t, &bodies, http.MethodDelete, "/audit_export/sinks/"+otlpID, `{"reason":"replaced"}`)
	require.Equal(t, http.StatusNoContent, code)
	code, refused = h.do(t, &bodies, http.MethodGet, "/audit_export/sinks/"+otlpID, "")
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, auditexport.SinkErrNotFound, refused["code"])

	// The audit trail of E4.3a: create, secret, update and backfill events
	// in the security audit, and an admin audit row for each change.
	hookActions := securityAuditActions(t, h.pool, hookID)
	require.Contains(t, hookActions, auditexport.ActionSinkCreated)
	require.Contains(t, hookActions, auditexport.ActionSinkSecretChanged)
	require.Contains(t, hookActions, auditexport.ActionSinkUpdated)
	otlpActions := securityAuditActions(t, h.pool, otlpID)
	require.Contains(t, otlpActions, auditexport.ActionSinkCreated)
	require.Contains(t, otlpActions, auditexport.ActionSinkBackfillRequested)
	require.Contains(t, otlpActions, auditexport.ActionSinkDeleted)
	admins := strings.Join(h.recorder.actions(), "\n")
	for _, want := range []string{"created export sink corp_hook", "changed export sink corp_hook", "requested a backfill of export sink corp_otlp",
		"deleted export sink corp_otlp"} {
		require.Contains(t, admins, want)
	}

	// No answer, admin audit row or security audit event holds a plaintext.
	var outbox string
	require.NoError(t, h.pool.QueryRow(context.Background(),
		`SELECT coalesce(string_agg(event::text, ' '), '') FROM elitea_runtime.security_audit_outbox`).Scan(&outbox))
	all := strings.Join(bodies, "\n") + admins + outbox
	for _, secret := range []string{sinkHMACSecret, sinkHeaderValue, sinkOTLPValue, sinkPseudonymText, sinkURLToken} {
		require.NotContains(t, all, secret)
	}
}

// The sink read shows the health and the dead letters; the re-drive marks
// them (all, or a range), is audited, and refuses a bad range or an
// unknown sink.
func TestAuditExportSinkRedriveAndHealthRead(t *testing.T) {
	h := newSinkRoutes(t)
	var bodies []string
	ctx := context.Background()
	code, created := h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
	  "name":"redrive_otlp","type":"otlp","target":"https://siem.acme.example","secrets":{"otlp_headers":%s}}`,
		jsonString(`{"x-api-key":"`+sinkOTLPValue+`"}`)))
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	id := created["id"].(string)
	require.Equal(t, "ok", created["health"])
	require.EqualValues(t, 0, created["dead_letters"])

	// Two dead letters, one old; and a pause.
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{old, time.Now()} {
		_, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event, stream, dead_lettered_at)
VALUES ($1, $2, 'redrive_otlp', 'permanent rejection: receiver answered 400', 5, '{}', 'admin_audit', $3)`,
			fmt.Sprintf("admin_audit:%d", i+1), fmt.Sprintf("e-%d", i+1), at)
		require.NoError(t, err)
	}
	// A dead letter of a stream no relay of this export serves.
	_, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event, stream, dead_lettered_at)
VALUES ('run_step:1', 'e-3', 'redrive_otlp', 'permanent rejection: receiver answered 400', 5, '{}', 'run_steps', now())`)
	require.NoError(t, err)
	_, err = h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks
   SET health = 'paused', paused_reason = 'credential_refused', paused_since = now(),
       last_error_class = 'credential_refused', last_error_at = now() WHERE id = $1::uuid`, id)
	require.NoError(t, err)
	code, read := h.do(t, &bodies, http.MethodGet, "/audit_export/sinks/"+id, "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "paused", read["health"])
	require.Equal(t, "credential_refused", read["paused_reason"])
	require.Equal(t, "credential_refused", read["last_error_class"])
	require.NotEmpty(t, read["paused_since"])
	require.EqualValues(t, 3, read["dead_letters"])
	require.EqualValues(t, 0, read["dead_letters_redriving"])

	// A reversed range and an unknown sink are refused.
	code, refused := h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/dead_letters/redrive",
		`{"from":"2026-12-02T00:00:00Z","to":"2026-12-01T00:00:00Z"}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, auditexport.RedriveBadRange, refused["code"])
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10/dead_letters/redrive", "")
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, auditexport.RedriveSinkNotFound, refused["code"])

	// The range: only the old one.
	code, marked := h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/dead_letters/redrive",
		`{"from":"2026-11-30T00:00:00Z","to":"2026-12-02T00:00:00Z"}`)
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.Equal(t, id, marked["sink_id"])
	require.EqualValues(t, 1, marked["marked"])
	require.EqualValues(t, 0, marked["unserved"])
	require.Equal(t, "2026-11-30T00:00:00Z", marked["from"])
	// No body: all of them on the served streams; the run step row is
	// counted, not marked, as nothing would send it.
	code, marked = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/dead_letters/redrive", "")
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.EqualValues(t, 2, marked["marked"])
	require.EqualValues(t, 1, marked["unserved"])
	_, read = h.do(t, &bodies, http.MethodGet, "/audit_export/sinks/"+id, "")
	require.EqualValues(t, 2, read["dead_letters_redriving"])

	// A disabled sink is refused: no relay sends its dead letters.
	_, err = h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET enabled = false WHERE id = $1::uuid`, id)
	require.NoError(t, err)
	code, refused = h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/dead_letters/redrive", "")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, auditexport.RedriveSinkDisabled, refused["code"])

	require.Contains(t, securityAuditActions(t, h.pool, id), auditexport.ActionSinkRedriveRequested)
	admins := strings.Join(h.recorder.actions(), "\n")
	require.Contains(t, admins, "requested a re-drive of 1 dead letters of export sink redrive_otlp (from 2026-11-30T00:00:00Z to 2026-12-02T00:00:00Z)")
	require.Contains(t, admins, "requested a re-drive of 2 dead letters of export sink redrive_otlp (all)")
	require.NotContains(t, strings.Join(bodies, "\n"), sinkOTLPValue)
}

// Send test event: the receiver's 200, 401 and 500 are shown; the event is
// a platform.sink_test with no chain; no ledger row and no dead letter is
// written; a second test in 10 seconds is refused; the test is audited.
func TestAuditExportSinkTestShowsTheReceiversAnswer(t *testing.T) {
	h := newSinkRoutes(t)
	receiver := exporttest.NewWebhookReceiver(t, sinkSigningKey)
	receiver.RequireHeader("X-Api-Key", sinkHeaderValue)
	var bodies []string
	code, sink := h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
	  "name":"test_hook","type":"webhook","target":%q,"auth_mode":"static_header_hmac",
	  "options":{"egressAllowlist":["127.0.0.1"]},
	  "secrets":{"hmac_keys":%s,"static_headers":%s}}`,
		receiver.URL(), jsonString(sinkHMACDocument()), jsonString(`{"X-Api-Key":"`+sinkHeaderValue+`"}`)))
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	id := sink["id"].(string)
	test := func() (int, map[string]any) {
		h.now = h.now.Add(auditexport.TestInterval)
		return h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/test", "")
	}

	code, result := test()
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkTestDelivered, result["outcome"])
	require.EqualValues(t, 200, result["status"])
	require.EqualValues(t, 1, result["delivery_seq"])
	eventID := result["event_id"].(string)
	require.Equal(t, 1, receiver.Delivered(eventID))
	var envelope map[string]any
	for _, batch := range receiver.Batches() {
		for _, e := range batch.Events {
			if e.EventID == eventID {
				require.NoError(t, json.Unmarshal([]byte(e.Body), &envelope))
			}
		}
	}
	require.NotNil(t, envelope)
	require.Equal(t, auditexport.SinkTestType, envelope["signal"].(map[string]any)["type"])
	require.NotContains(t, envelope, "chain")

	// A second test inside the window is refused.
	code, refused := h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/test", "")
	require.Equal(t, http.StatusTooManyRequests, code)
	require.Equal(t, auditexport.SinkErrTestRateLimited, refused["code"])

	receiver.SetStatus(http.StatusUnauthorized)
	code, result = test()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, auditexport.SinkTestRefused, result["outcome"])
	require.EqualValues(t, 401, result["status"])
	require.EqualValues(t, 0, result["delivery_seq"])

	receiver.SetStatus(http.StatusInternalServerError)
	code, result = test()
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 500, result["status"])
	require.Equal(t, 3, receiver.Requests(), "a refused test is never retried")

	// No ledger row, no dead letter; one counter value taken.
	var ledger, dead int
	var counter int64
	ctx := context.Background()
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals WHERE canonical::text LIKE '%platform.sink_test%'`).Scan(&ledger))
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_dead_letters`).Scan(&dead))
	require.NoError(t, h.pool.QueryRow(ctx, `SELECT delivery_seq_next FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, id).Scan(&counter))
	require.Zero(t, ledger)
	require.Zero(t, dead)
	require.EqualValues(t, 1, counter)

	// Audited: three tests in the security audit and the admin audit.
	tested := 0
	for _, a := range securityAuditActions(t, h.pool, id) {
		if a == auditexport.ActionSinkTested {
			tested++
		}
	}
	require.Equal(t, 3, tested)
	require.Contains(t, strings.Join(h.recorder.actions(), "\n"), "tested export sink test_hook: the receiver answered 401")

	all := strings.Join(bodies, "\n")
	for _, secret := range []string{sinkHMACSecret, sinkHeaderValue} {
		require.NotContains(t, all, secret)
	}
	for _, header := range receiver.Headers() {
		require.False(t, bytes.Contains([]byte(all), []byte(header.Get("X-Elitea-Signature"))) && header.Get("X-Elitea-Signature") != "")
	}
}

// A splunk_hec sink through the routes (ADR-0058 E4.7): saved with its
// sealed hec_token and ack, refused without ack, and its Send test event
// reaches the HEC mock with the token, acknowledged. The token is never in
// an answer.
func TestAuditExportSinkSplunkHECRoundTrip(t *testing.T) {
	h := newSinkRoutes(t)
	const token = "9a1f3c5e-routes-hec-token-never-returned"
	mock := exporttest.NewHECReceiver(t, token)
	var bodies []string
	create := func(options string) (int, map[string]any) {
		return h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
		  "name":"corp_splunk","type":"webhook","target":%q,"format":"splunk_hec",
		  "options":%s,"secrets":{"hec_token":%q}}`, mock.URL(), options, token))
	}
	code, refused := create(`{"egressAllowlist":["127.0.0.1"]}`)
	require.Equal(t, http.StatusBadRequest, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkErrInvalidDefinition, refused["code"])
	require.Contains(t, bodies[len(bodies)-1], "options.ack is required")

	code, sink := create(`{"egressAllowlist":["127.0.0.1"],"ack":"required"}`)
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.AuthModeHECToken, sink["auth_mode"])
	require.Equal(t, []any{auditexport.SecretHECToken}, sink["secrets_set"])
	id := sink["id"].(string)

	h.now = h.now.Add(auditexport.TestInterval)
	code, result := h.do(t, &bodies, http.MethodPost, "/audit_export/sinks/"+id+"/test", "")
	require.Equal(t, http.StatusOK, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkTestDelivered, result["outcome"], bodies[len(bodies)-1])
	require.Equal(t, 1, mock.Delivered(result["event_id"].(string)))
	require.Equal(t, 1, mock.TrueReads(), "the test waits for the indexer acknowledgement")
	require.NotContains(t, strings.Join(bodies, "\n"), token)
}

// An OAuth2 webhook sink and a syslog sink through the routes (ADR-0058
// E4.14, E4.5): the OAuth2 client secret is sealed and only named in
// secrets_set; an administrator sink is refused a client assertion file (it
// would read a file on the pod) and a token endpoint the allowlist does not
// admit; a syslog sink saves with type syslog, cef and octet_counting, and
// is refused a plain TCP target. No answer holds the secret.
func TestAuditExportSinkOAuth2AndSyslogRoundTrip(t *testing.T) {
	h := newSinkRoutes(t)
	const secret = "oauth-client-secret-of-the-route-test-never-returned"
	var bodies []string
	webhook := func(name, options string) (int, map[string]any) {
		return h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{
		  "name":%q,"type":"webhook","target":"https://siem.acme.example/in","auth_mode":"oauth2_client_credentials",
		  "options":%s,"secrets":{"oauth_client_secret":%q}}`, name, options, secret))
	}
	code, sink := webhook("corp_oauth", `{"tokenUrl":"https://siem.acme.example/oauth2/token","clientId":"elitea-export","clientAuth":"client_secret"}`)
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.AuthModeOAuth2, sink["auth_mode"])
	require.Equal(t, []any{auditexport.SecretOAuthClientSecret}, sink["secrets_set"])

	code, refused := webhook("corp_file", `{"tokenUrl":"https://siem.acme.example/oauth2/token","clientId":"elitea-export","clientAuth":"client_assertion_file","clientAssertionFile":"/var/run/secrets/tokens/token"}`)
	require.Equal(t, http.StatusBadRequest, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkErrInvalidDefinition, refused["code"])
	require.Contains(t, bodies[len(bodies)-1], "only an operator sink")

	code, refused = webhook("corp_elsewhere", `{"tokenUrl":"https://login.elsewhere.example/oauth2/token","clientId":"elitea-export","clientAuth":"client_secret"}`)
	require.Equal(t, http.StatusForbidden, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkErrTargetNotAllowed, refused["code"])
	require.Contains(t, bodies[len(bodies)-1], "token endpoint")

	syslog := func(name, target string) (int, map[string]any) {
		return h.do(t, &bodies, http.MethodPost, admin.AuditExportSinksPath, fmt.Sprintf(`{"name":%q,"type":"syslog","target":%q}`, name, target))
	}
	code, sink = syslog("corp_syslog", "syslog+tls://siem.acme.example:6514")
	require.Equal(t, http.StatusCreated, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkTypeSyslog, sink["type"])
	require.Equal(t, auditexport.FormatCEF, sink["format"])
	require.Equal(t, auditexport.FramingOctetCounting, sink["framing"])
	require.Equal(t, auditexport.AuthModeTLS, sink["auth_mode"])
	code, refused = syslog("corp_plain", "tcp://siem.acme.example:514")
	require.Equal(t, http.StatusBadRequest, code, bodies[len(bodies)-1])
	require.Equal(t, auditexport.SinkErrInvalidDefinition, refused["code"])

	code, list := h.do(t, &bodies, http.MethodGet, admin.AuditExportSinksPath, "")
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 2, list["total"])
	require.NotContains(t, strings.Join(bodies, "\n"), secret)
}

// Without the services every route answers 503 sink_store_unavailable.
func TestAuditExportSinkRoutesWithoutServicesAnswer503(t *testing.T) {
	router := sinkRouter(admin.NewHandler(nil, admin.WithAuditExportSinks(nil)), 7)
	const sink = "/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10"
	for _, rt := range [][2]string{
		{http.MethodGet, admin.AuditExportSinksPath}, {http.MethodPost, admin.AuditExportSinksPath},
		{http.MethodGet, sink}, {http.MethodPut, sink}, {http.MethodDelete, sink},
		{http.MethodPost, sink + "/test"}, {http.MethodPost, sink + "/backfill"},
		{http.MethodPost, sink + "/dead_letters/redrive"}, {http.MethodGet, admin.AuditExportSettingsPath},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), rt[0], rt[1], strings.NewReader(`{}`)))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rt)
		require.Contains(t, rec.Body.String(), admin.SinkErrStoreUnavailable)
	}
}
