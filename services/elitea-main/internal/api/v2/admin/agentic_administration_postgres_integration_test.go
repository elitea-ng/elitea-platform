package admin_test

// The agentic_administration section through the real handler against a real
// migrated PostgreSQL (ADR-0064 section 9, issue 3809): a fresh install reads
// off, a save is one config.changed event, a widening save is marked
// agentic_admin_widened, a narrowing one runs the subscribers, the surface
// reads the section on every call, and a value above its ceiling is refused
// with nothing stored. Runs when ELITEA_TEST_DATABASE_URL is set.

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

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const agenticPath = "/admin/plugin_config_values/administration/agentic_administration"

func agenticEnvironment(t *testing.T) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newConfigPool(t)
	applySecurityAuditOutbox(t, context.Background(), pool)
	principal := auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com"}
	router := configRouter(admin.NewHandler(pool,
		admin.WithPermissionResolver(grantingResolver("admin.auth.users.super_admin", "runtime.plugins"))), &principal)
	env := func(string) (string, bool) { return "", false }
	agenticadmin.WirePool(pool, env, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { agenticadmin.Wire(nil, false, nil); agenticadmin.ResetHooks() })
	// The reason middleware reads the reason code and puts it on the context;
	// a request that sends the test header carries one.
	withReason := chi.NewRouter()
	withReason.Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Reason") != "" {
			r = r.WithContext(audit.ContextWithReasonCode(r.Context(), adminaccess.ReasonRequest))
		}
		router.ServeHTTP(w, r)
	}))
	return pool, withReason
}

func agenticEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT array_to_string(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'reasons')), ',')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed'
  AND event->'data'->>'action' = 'config.agentic_administration.changed'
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

// putAgentic saves values with a reason code on the request, as the console
// sends one for a save that widens.
func putAgentic(t *testing.T, router chi.Router, values map[string]any) int {
	t.Helper()
	return putAgenticWith(t, router, values, true).Code
}

func putAgenticWith(t *testing.T, router chi.Router, values map[string]any, reason bool) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"values": values})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, agenticPath, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	if reason {
		req.Header.Set("X-Test-Reason", "1")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestAgenticAdministrationSaveFlow(t *testing.T) {
	pool, router := agenticEnvironment(t)
	ctx := t.Context()

	// A fresh install: the section reads off and the surface is off.
	recorder := configDo(t, router, http.MethodGet, agenticPath, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET status = %d (body %s)", recorder.Code, recorder.Body)
	}
	body := decodeConfigBody(t, recorder)
	for _, key := range agenticadmin.Switches {
		if body.Values[key] != false {
			t.Errorf("fresh install: %s = %v, want false", key, body.Values[key])
		}
	}
	if body.Values[agenticadmin.KeyPlansPerHour] != float64(30) || body.Values[agenticadmin.KeyReadsPerHour] != float64(600) {
		t.Errorf("fresh install limits: %v", body.Values)
	}
	if got := agenticadmin.Settings(ctx); got.Enabled || got.WritesEnabled {
		t.Fatalf("fresh install surface: %+v", got)
	}

	// A value above its ceiling is refused and nothing is stored.
	if code := putAgentic(t, router, map[string]any{"enabled": true, agenticadmin.KeyAppliesPerHour: 41}); code != http.StatusBadRequest {
		t.Fatalf("above the ceiling: status %d, want 400", code)
	}
	if _, ok := storedValueSQL(t, pool, agenticadmin.Section, "enabled"); ok {
		t.Fatal("a refused save stored a value")
	}
	if events := agenticEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused save wrote events: %q", events)
	}

	// Turning the endpoint on widens: one event marked agentic_admin_widened,
	// and the next call of the surface sees it.
	if code := putAgentic(t, router, map[string]any{"enabled": true}); code != http.StatusOK {
		t.Fatalf("enable: status %d", code)
	}
	if got := agenticadmin.Settings(ctx); !got.Enabled || got.WritesEnabled {
		t.Fatalf("after enabling: %+v", got)
	}
	// Writes are critical.
	if code := putAgentic(t, router, map[string]any{"writes_enabled": true, "rate_limit_plans_per_hour": 120}); code != http.StatusOK {
		t.Fatalf("writes: status %d", code)
	}
	if got := agenticadmin.Settings(ctx); !got.WritesEnabled || got.RateLimits.PlansPerHour != 120 {
		t.Fatalf("after writes: %+v", got)
	}
	// Saving the same values again, and lowering, are not widenings.
	if code := putAgentic(t, router, map[string]any{"writes_enabled": true, "rate_limit_plans_per_hour": 10}); code != http.StatusOK {
		t.Fatalf("lower: status %d", code)
	}

	var narrowed []agenticadmin.Narrowing
	agenticadmin.OnNarrowed(func(_ context.Context, n agenticadmin.Narrowing) error {
		narrowed = append(narrowed, n)
		return nil
	})
	if code := putAgentic(t, router, map[string]any{"assistant_enabled": true}); code != http.StatusOK {
		t.Fatalf("assistant: status %d", code)
	}
	if code := putAgentic(t, router, map[string]any{"assistant_enabled": false}); code != http.StatusOK {
		t.Fatalf("assistant off: status %d", code)
	}
	if code := putAgentic(t, router, map[string]any{"enabled": false}); code != http.StatusOK {
		t.Fatalf("disable: status %d", code)
	}
	// The switch-on runs its subscribers inside the save: a failure keeps the
	// surface off and writes nothing, and only a switch-on runs them.
	runs, failure := 0, errors.New("the cleanup failed")
	agenticadmin.BeforeEnabled(func(context.Context, pgx.Tx) error { runs++; return failure })
	if code := putAgentic(t, router, map[string]any{"enabled": true}); code < 500 {
		t.Fatalf("a switch-on whose cleanup failed: status %d", code)
	}
	if got := agenticadmin.Settings(ctx); got.Enabled || runs != 1 {
		t.Fatalf("after the refused switch-on: %+v, %d runs", got, runs)
	}
	if code := putAgentic(t, router, map[string]any{"rate_limit_plans_per_hour": 9}); code != http.StatusOK || runs != 1 {
		t.Fatalf("a save that keeps it off: status %d, %d runs", code, runs)
	}

	if want := []agenticadmin.Narrowing{{AssistantOff: true}, {EnabledOff: true}}; !slices.Equal(narrowed, want) {
		t.Fatalf("subscribers saw %+v, want %+v", narrowed, want)
	}
	if got := agenticadmin.Settings(ctx); got.Enabled || got.WritesEnabled || got.AssistantEnabled {
		t.Fatalf("after disabling: %+v", got)
	}

	events := agenticEvents(t, pool)
	if len(events) != 7 {
		t.Fatalf("events %q, want seven (the refused saves wrote none)", events)
	}
	const marker = "control_disabled:agentic_admin_widened"
	for i, want := range []struct {
		widened  bool
		contains string
	}{
		{true, "widened:enabled"},
		{true, "widened:writes_enabled,widened:rate_limit_plans_per_hour,critical"},
		{false, "key:rate_limit_plans_per_hour"},
		{true, "widened:assistant_enabled"},
		{false, "key:assistant_enabled"},
		{false, "key:enabled"},
		{false, "key:rate_limit_plans_per_hour"},
	} {
		if strings.Contains(events[i], marker) != want.widened || !strings.Contains(events[i], want.contains) {
			t.Errorf("event %d = %q, want widened=%v containing %q", i, events[i], want.widened, want.contains)
		}
	}
	if !strings.HasSuffix(events[5], "state:disabled") || !strings.HasSuffix(events[0], "state:enabled,"+marker) {
		t.Errorf("state reasons: %q ... %q", events[0], events[5])
	}
}

// The boot flag forces the surface off whatever the stored section says, and
// the section itself keeps what the administrator saved.
func TestAgenticAdministrationBootFlagForcesTheSurfaceOff(t *testing.T) {
	pool, router := agenticEnvironment(t)
	if code := putAgentic(t, router, map[string]any{"enabled": true, "writes_enabled": true}); code != http.StatusOK {
		t.Fatalf("save: status %d", code)
	}
	forced := func(k string) (string, bool) { return "true", k == agenticadmin.ForceOffEnv }
	agenticadmin.WirePool(pool, forced, slog.New(slog.DiscardHandler))
	if got := agenticadmin.Settings(t.Context()); got.Enabled || got.WritesEnabled || !got.ForcedOff {
		t.Fatalf("with the flag: %+v", got)
	}
	if raw, _ := storedValueSQL(t, pool, agenticadmin.Section, "enabled"); raw != "true" {
		t.Fatalf("the flag changed the stored section: %q", raw)
	}
}

// An unreadable section reads off through the real source: the table is gone.
func TestAgenticAdministrationUnreadableSectionIsOff(t *testing.T) {
	pool, router := agenticEnvironment(t)
	if code := putAgentic(t, router, map[string]any{"enabled": true}); code != http.StatusOK {
		t.Fatalf("save: status %d", code)
	}
	if !agenticadmin.Settings(t.Context()).Enabled {
		t.Fatal("not enabled before the fault")
	}
	pool.Close()
	if got := agenticadmin.Settings(t.Context()); got.Enabled {
		t.Fatalf("the surface is on with the store closed: %+v", got)
	}
}

// Once the warning period of ADR-0059 is over a widening save without a
// reason code answers 400 reason_required and stores nothing; a save that only
// narrows or keeps the settings needs none. The handler asks, because the
// middleware cannot tell the two apart without the stored row.
func TestAgenticAdministrationWideningNeedsAReasonCode(t *testing.T) {
	pool, router := agenticEnvironment(t)
	for name, values := range map[string]map[string]any{
		"a switch on":      {"enabled": true},
		"writes on":        {"writes_enabled": true},
		"a limit raised":   {"rate_limit_reads_per_hour": 900},
		"on with a lower":  {"assistant_enabled": true, "rate_limit_plans_per_hour": 5},
		"personal data on": {"personal_data_external": true},
	} {
		rec := putAgenticWith(t, router, values, false)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), adminaccess.CodeReasonRequired) {
			t.Errorf("%s without a reason: %d %s, want 400 reason_required", name, rec.Code, rec.Body)
		}
	}
	if _, ok := storedValueSQL(t, pool, agenticadmin.Section, "enabled"); ok {
		t.Fatal("a refused save stored a value")
	}
	if events := agenticEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused save wrote events: %q", events)
	}

	if code := putAgentic(t, router, map[string]any{"enabled": true, "rate_limit_reads_per_hour": 900}); code != http.StatusOK {
		t.Fatalf("with a reason: %d", code)
	}
	// Narrowing, and saving what is stored, ask for nothing.
	for name, values := range map[string]map[string]any{
		"a limit lowered": {"rate_limit_reads_per_hour": 100},
		"the same again":  {"rate_limit_reads_per_hour": 100},
		"a model name":    {"assistant_model": "m"},
		"a switch off":    {"enabled": false},
		"off again":       {"enabled": false},
	} {
		if rec := putAgenticWith(t, router, values, false); rec.Code != http.StatusOK {
			t.Errorf("%s without a reason: %d %s, want 200", name, rec.Code, rec.Body)
		}
	}
}
