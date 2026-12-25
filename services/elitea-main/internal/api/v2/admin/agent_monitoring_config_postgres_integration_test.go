package admin_test

// The agent_monitoring section over a real database (ADR-0040 Amendment 1,
// A1.2, A1.5; issue 4129): the switch needs a browser session, turning it on
// records when, and a cap outside its bound is refused.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func monitoringRouter(t *testing.T, source auth.AuthenticationSource, tokenID string) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newConfigPool(t)
	principal := auth.User{ID: objectids.TokenIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com", AuthType: "session", TokenID: tokenID}
	handler := admin.NewHandler(pool, admin.WithPermissionResolver(grantingResolver(fullAdministrator()...)))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if source != auth.AuthenticationSourceUnknown {
				ctx = auth.ContextWithAuthenticatedUser(ctx, principal, source)
			} else {
				ctx = auth.ContextWithUser(ctx, principal)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Get("/admin/plugin_config_values/administration/{plugin}", handler.AdministrationPluginConfigValues)
	router.Put("/admin/plugin_config_values/administration/{plugin}", handler.AdministrationPluginConfigValuesSave)
	return pool, router
}

func saveMonitoring(t *testing.T, router chi.Router, values map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return configDo(t, router, http.MethodPut, "/admin/plugin_config_values/administration/agent_monitoring",
		map[string]any{"values": values})
}

func TestMonitoringSwitchNeedsABrowserSessionAndRecordsWhenItWentOn(t *testing.T) {
	// A token, an API key and a request with no recorded source cannot change it.
	for name, setup := range map[string]struct {
		source auth.AuthenticationSource
		token  string
	}{
		"token":                          {auth.AuthenticationSourceToken, "00000000-0000-0000-0000-000000000099"},
		"api key":                        {auth.AuthenticationSourceAPIKey, "99"},
		"no source":                      {auth.AuthenticationSourceUnknown, ""},
		"a session that carries a token": {auth.AuthenticationSourceSession, "00000000-0000-0000-0000-000000000099"},
	} {
		pool, router := monitoringRouter(t, setup.source, setup.token)
		rec := saveMonitoring(t, router, map[string]any{"chat_history_enabled": true})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "monitoring.session_required") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if _, found := storedValueSQL(t, pool, "agent_monitoring", "chat_history_enabled"); found {
			t.Errorf("%s: the switch was stored", name)
		}
	}

	pool, router := monitoringRouter(t, auth.AuthenticationSourceSession, "")
	// A save of the caps alone needs no session and records no time.
	if rec := saveMonitoring(t, router, map[string]any{"max_turns_per_agent": 40}); rec.Code != http.StatusOK {
		t.Fatalf("caps: %d %s", rec.Code, rec.Body)
	}
	if _, found := storedValueSQL(t, pool, "agent_monitoring", "chat_history_enabled_since"); found {
		t.Fatal("a save that did not touch the switch recorded a time")
	}
	if rec := saveMonitoring(t, router, map[string]any{"chat_history_enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("switch on: %d %s", rec.Code, rec.Body)
	}
	first, found := storedValueSQL(t, pool, "agent_monitoring", "chat_history_enabled_since")
	if !found {
		t.Fatal("turning the switch on recorded no time")
	}
	// Saving "on" again is not turning it on.
	time.Sleep(20 * time.Millisecond)
	saveMonitoring(t, router, map[string]any{"chat_history_enabled": true})
	if again, _ := storedValueSQL(t, pool, "agent_monitoring", "chat_history_enabled_since"); again != first {
		t.Fatalf("a repeated save moved the time: %s -> %s", first, again)
	}
	// Off, then on again: the time moves, so no earlier consent counts.
	saveMonitoring(t, router, map[string]any{"chat_history_enabled": false})
	time.Sleep(20 * time.Millisecond)
	saveMonitoring(t, router, map[string]any{"chat_history_enabled": true})
	if second, _ := storedValueSQL(t, pool, "agent_monitoring", "chat_history_enabled_since"); second == first {
		t.Fatal("turning the switch off and on again did not move the time")
	}
	// The time is not a field of the form: it cannot be set by a save.
	if rec := saveMonitoring(t, router, map[string]any{"chat_history_enabled_since": "2020-01-01T00:00:00Z"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("a caller set the time: %d %s", rec.Code, rec.Body)
	}
}

func TestMonitoringCapsOutsideTheirBoundsAreRefused(t *testing.T) {
	pool, router := monitoringRouter(t, auth.AuthenticationSourceSession, "")
	for name, values := range map[string]map[string]any{
		"lookback": {"lookback_days": 91}, "per agent": {"max_turns_per_agent": 201},
		"share": {"max_user_share_percent": 9}, "watched": {"max_watched_agents": 26},
		"min above max": {"max_turns_per_agent": 10, "min_turns": 11}, "reevaluate": {"reevaluate_days": 31},
	} {
		if rec := saveMonitoring(t, router, values); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	for _, key := range []string{"lookback_days", "max_turns_per_agent", "max_user_share_percent", "max_watched_agents", "min_turns", "reevaluate_days"} {
		if _, found := storedValueSQL(t, pool, "agent_monitoring", key); found {
			t.Errorf("%s was stored by a refused save", key)
		}
	}
}
