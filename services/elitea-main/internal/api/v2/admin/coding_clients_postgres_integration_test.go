package admin_test

// The coding_clients section through the real handler against a real migrated
// PostgreSQL (ADR-0064 Amendment 2, A2.11, issue 4275): a fresh install reads
// closed, a save is one config.changed event, a widening save is marked
// agentic_admin_widened and needs a reason, a narrowing one runs the
// subscribers, an opening one runs the switch-on subscribers inside the save,
// and a value outside its range is refused with nothing stored. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const codingPath = "/admin/plugin_config_values/administration/coding_clients"

func codingEnvironment(t *testing.T, boot codingclients.Boot, permissions ...string) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newConfigPool(t)
	applySecurityAuditOutbox(t, context.Background(), pool)
	principal := auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com"}
	if len(permissions) == 0 {
		permissions = []string{"admin.auth.users.super_admin", "runtime.plugins"}
	}
	router := configRouter(admin.NewHandler(pool, admin.WithPermissionResolver(grantingResolver(permissions...))), &principal)
	codingclients.WirePool(pool, boot, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { codingclients.Wire(nil, codingclients.Boot{}, nil); codingclients.ResetHooks() })
	withReason := chi.NewRouter()
	withReason.Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Reason") != "" {
			r = r.WithContext(audit.ContextWithReasonCode(r.Context(), adminaccess.ReasonRequest))
		}
		router.ServeHTTP(w, r)
	}))
	return pool, withReason
}

func codingEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT array_to_string(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'reasons')), ',')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed'
  AND event->'data'->>'action' = 'config.coding_clients.changed'
ORDER BY seq`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func putCoding(t *testing.T, router chi.Router, values map[string]any, reason bool) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"values": values})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, codingPath, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	if reason {
		req.Header.Set("X-Test-Reason", "1")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestCodingClientsSaveFlow(t *testing.T) {
	pool, router := codingEnvironment(t, codingclients.Boot{Issuer: codingmeta.IssuerNative, GovernedConfigured: true})
	ctx := t.Context()

	// A fresh install: everything reads off.
	recorder := configDo(t, router, http.MethodGet, codingPath, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET status = %d (body %s)", recorder.Code, recorder.Body)
	}
	body := decodeConfigBody(t, recorder)
	for _, key := range codingclients.Switches {
		if body.Values[key] != false {
			t.Errorf("fresh install: %s = %v, want false", key, body.Values[key])
		}
	}
	if got := codingclients.Settings(ctx); got.Open(nativeauth.ResourceProjectMCP) || got.Open(nativeauth.ResourceModel) {
		t.Fatalf("fresh install: %+v", got)
	}

	// Refused with nothing stored: above a ceiling, an idle time above the cap,
	// an issuer that is no choice.
	for name, values := range map[string]map[string]any{
		"above the ceiling": {"llm_enabled": true, codingclients.KeyModelSessionDays: 91},
		"idle above cap":    {"llm_enabled": true, codingclients.KeyModelIdleDays: 20, codingclients.KeyModelSessionDays: 10},
		"a bad issuer":      {"llm_enabled": true, codingclients.KeyProjectMCPIssuer: "other"},
		"a short window":    {"llm_enabled": true, codingclients.KeyConsentMaxAge: 5},
	} {
		if rec := putCoding(t, router, values, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d (%s), want 400", name, rec.Code, rec.Body)
		}
	}
	if _, ok := storedValueSQL(t, pool, codingclients.Section, "llm_enabled"); ok {
		t.Fatal("a refused save stored a value")
	}
	if events := codingEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused save wrote events: %q", events)
	}

	// The subscribers: a switch-on runs the enable hook inside the save, a
	// switch-off runs the narrowing hook after it.
	var opened []codingclients.Opening
	var narrowed []codingclients.Narrowing
	codingclients.BeforeEnabled(func(_ context.Context, _ pgx.Tx, o codingclients.Opening) error {
		opened = append(opened, o)
		return nil
	})
	codingclients.OnNarrowed(func(_ context.Context, n codingclients.Narrowing) error {
		narrowed = append(narrowed, n)
		return nil
	})

	if rec := putCoding(t, router, map[string]any{"llm_enabled": true}, true); rec.Code != http.StatusOK {
		t.Fatalf("enable the model endpoint: %d %s", rec.Code, rec.Body)
	}
	if got := codingclients.Settings(ctx); !got.Open(nativeauth.ResourceModel) || got.Open(nativeauth.ResourceProjectMCP) {
		t.Fatalf("after enabling the model endpoint: %+v", got)
	}
	if rec := putCoding(t, router, map[string]any{"project_mcp_enabled": true, codingclients.KeyProjectMCPSessionDays: 60}, true); rec.Code != http.StatusOK {
		t.Fatalf("enable the project server: %d %s", rec.Code, rec.Body)
	}
	if rec := putCoding(t, router, map[string]any{"dynamic_registration": true}, true); rec.Code != http.StatusOK {
		t.Fatalf("registration: %d %s", rec.Code, rec.Body)
	}
	// Narrowing: the model endpoint off, then a lifetime lowered, then the issuer
	// moved to the governed one (which closes the project server).
	if rec := putCoding(t, router, map[string]any{"llm_enabled": false}, false); rec.Code != http.StatusOK {
		t.Fatalf("disable the model endpoint: %d %s", rec.Code, rec.Body)
	}
	if rec := putCoding(t, router, map[string]any{codingclients.KeyProjectMCPSessionDays: 20}, false); rec.Code != http.StatusOK {
		t.Fatalf("lower a lifetime: %d %s", rec.Code, rec.Body)
	}
	if rec := putCoding(t, router, map[string]any{codingclients.KeyProjectMCPIssuer: "governed_inbound"}, true); rec.Code != http.StatusOK {
		t.Fatalf("issuer: %d %s", rec.Code, rec.Body)
	}
	if got := codingclients.Settings(ctx); got.Open(nativeauth.ResourceProjectMCP) || got.Open(nativeauth.ResourceModel) {
		t.Fatalf("after closing: %+v", got)
	}

	if want := []codingclients.Opening{{Model: true}, {ProjectMCP: true}}; !slices.Equal(opened, want) {
		t.Fatalf("switch-on subscribers saw %+v, want %+v", opened, want)
	}
	if want := []codingclients.Narrowing{{ModelOff: true}, {ProjectMCPOff: true}}; !slices.Equal(narrowed, want) {
		t.Fatalf("switch-off subscribers saw %+v, want %+v", narrowed, want)
	}

	const marker = "control_disabled:agentic_admin_widened"
	events := codingEvents(t, pool)
	if len(events) != 6 {
		t.Fatalf("events %q, want six (the refused saves wrote none)", events)
	}
	for i, want := range []struct {
		widened  bool
		contains string
	}{
		{true, "widened:llm_enabled"},
		{true, "widened:project_mcp_enabled"},
		{true, "widened:dynamic_registration"},
		{false, "key:llm_enabled"},
		{false, "key:project_mcp_session_days"},
		{true, "widened:project_mcp_issuer"},
	} {
		if strings.Contains(events[i], marker) != want.widened || !strings.Contains(events[i], want.contains) {
			t.Errorf("event %d = %q, want widened=%v containing %q", i, events[i], want.widened, want.contains)
		}
	}
}

// A widening save without a reason code answers 400 reason_required and stores
// nothing; a save that only narrows or keeps the settings needs none.
func TestCodingClientsWideningNeedsAReasonCode(t *testing.T) {
	pool, router := codingEnvironment(t, codingclients.Boot{Issuer: codingmeta.IssuerNative, GovernedConfigured: true})
	for name, values := range map[string]map[string]any{
		"the project server on": {"project_mcp_enabled": true},
		"the model endpoint on": {"llm_enabled": true},
		"registration on":       {"dynamic_registration": true},
		"a lifetime raised":     {codingclients.KeyModelSessionDays: 60},
		"the window raised":     {codingclients.KeyConsentMaxAge: 600},
		"the issuer changed":    {codingclients.KeyProjectMCPIssuer: "governed_inbound"},
	} {
		rec := putCoding(t, router, values, false)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), adminaccess.CodeReasonRequired) {
			t.Errorf("%s without a reason: %d %s, want 400 reason_required", name, rec.Code, rec.Body)
		}
	}
	if _, ok := storedValueSQL(t, pool, codingclients.Section, "llm_enabled"); ok {
		t.Fatal("a refused save stored a value")
	}
	if events := codingEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused save wrote events: %q", events)
	}
	// Narrowing needs none.
	for name, values := range map[string]map[string]any{
		"off":           {"llm_enabled": false},
		"a lower cap":   {codingclients.KeyModelSessionDays: 7},
		"a lower limit": {codingclients.KeyConsentMaxAge: 15},
	} {
		if rec := putCoding(t, router, values, false); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s, want 200 with no reason", name, rec.Code, rec.Body)
		}
	}
}

// A switch-on whose cleanup fails keeps the resource closed and stores nothing.
func TestCodingClientsFailedSwitchOnCleanupKeepsItClosed(t *testing.T) {
	_, router := codingEnvironment(t, codingclients.Boot{})
	codingclients.BeforeEnabled(func(context.Context, pgx.Tx, codingclients.Opening) error {
		return errors.New("the cleanup failed")
	})
	if rec := putCoding(t, router, map[string]any{"llm_enabled": true}, true); rec.Code < 500 {
		t.Fatalf("a switch-on whose cleanup failed: %d", rec.Code)
	}
	if codingclients.Settings(t.Context()).Open(nativeauth.ResourceModel) {
		t.Fatal("the model endpoint is open after a failed switch-on")
	}
}

// Writes are the global administrator's: a caller without the permission is
// refused, and the section is not listed to them.
func TestCodingClientsIsForGlobalAdministratorsOnly(t *testing.T) {
	pool, router := codingEnvironment(t, codingclients.Boot{}, "runtime.plugins", "platform.config.manage")
	if rec := putCoding(t, router, map[string]any{"llm_enabled": true}, true); rec.Code != http.StatusForbidden {
		t.Fatalf("PUT without the permission: %d %s", rec.Code, rec.Body)
	}
	if rec := configDo(t, router, http.MethodGet, codingPath, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("GET without the permission: %d", rec.Code)
	}
	if _, ok := storedValueSQL(t, pool, codingclients.Section, "llm_enabled"); ok {
		t.Fatal("a refused save stored a value")
	}
}

// The boot flag forces both resources off whatever the stored section says, and
// the section keeps what the administrator saved.
func TestCodingClientsBootFlagForcesBothOff(t *testing.T) {
	pool, router := codingEnvironment(t, codingclients.Boot{})
	if rec := putCoding(t, router, map[string]any{"llm_enabled": true, "project_mcp_enabled": true}, true); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	codingclients.WirePool(pool, codingclients.Boot{ForceOff: true}, slog.New(slog.DiscardHandler))
	got := codingclients.Settings(t.Context())
	if got.Open(nativeauth.ResourceModel) || got.Open(nativeauth.ResourceProjectMCP) || !got.ForcedOff {
		t.Fatalf("with the flag: %+v", got)
	}
	if raw, _ := storedValueSQL(t, pool, codingclients.Section, "llm_enabled"); raw != "true" {
		t.Fatalf("the flag changed the stored section: %q", raw)
	}
}

// An unreadable section reads closed through the real source.
func TestCodingClientsUnreadableSectionIsClosed(t *testing.T) {
	pool, router := codingEnvironment(t, codingclients.Boot{})
	if rec := putCoding(t, router, map[string]any{"llm_enabled": true}, true); rec.Code != http.StatusOK {
		t.Fatalf("save: %d", rec.Code)
	}
	if !codingclients.Settings(t.Context()).Open(nativeauth.ResourceModel) {
		t.Fatal("not open before the fault")
	}
	pool.Close()
	if codingclients.Settings(t.Context()).Open(nativeauth.ResourceModel) {
		t.Fatal("open with the store closed")
	}
}

// What the console shows on an untouched install is what is in force: a boot
// flag that gives the switches their default reads as on, and the consent
// window reads as the boot value. The form compares its edit with these, so a
// save is asked for a reason exactly when the server counts it as widening.
func TestCodingClientsShowTheBootDefaults(t *testing.T) {
	_, router := codingEnvironment(t, codingclients.Boot{DefaultOn: true, ConsentMaxAge: 90 * time.Minute})
	recorder := configDo(t, router, http.MethodGet, codingPath, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET status = %d (body %s)", recorder.Code, recorder.Body)
	}
	values := decodeConfigBody(t, recorder).Values
	if values[codingclients.KeyProjectMCPEnabled] != true || values[codingclients.KeyModelEnabled] != true {
		t.Errorf("the switches read %v and %v with the flag true, want on", values[codingclients.KeyProjectMCPEnabled], values[codingclients.KeyModelEnabled])
	}
	if values[codingclients.KeyConsentMaxAge] != float64(90) {
		t.Errorf("the consent window reads %v, want the boot value 90", values[codingclients.KeyConsentMaxAge])
	}
	// Raising the window above the boot value widens, and without a reason is refused.
	if rec := putCoding(t, router, map[string]any{codingclients.KeyConsentMaxAge: 120}, false); rec.Code != http.StatusBadRequest {
		t.Errorf("raising the window with no reason: %d %s", rec.Code, rec.Body)
	}
	// Lowering it is a narrowing.
	if rec := putCoding(t, router, map[string]any{codingclients.KeyConsentMaxAge: 60}, false); rec.Code != http.StatusOK {
		t.Errorf("lowering the window: %d %s", rec.Code, rec.Body)
	}
}
