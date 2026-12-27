package adminaccess_test

// The narrow role suggestion on PostgreSQL (ADR-0059 R3.16, issue 2620): the
// route over centry.audit_events with the role-use columns of shared 0268.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type suggestionView struct {
	State     string `json:"state"`
	Actions   int    `json:"actions"`
	Truncated bool   `json:"truncated"`
	Roles     []struct {
		Name string `json:"name"`
	} `json:"roles"`
	Outside []struct {
		Method string `json:"method"`
		Route  string `json:"route"`
		Count  int    `json:"count"`
	} `json:"outside"`
	Unknown []struct {
		Route string `json:"route"`
	} `json:"unknown"`
}

// seedAuditRow writes one administration-mode audit row of user, ageDays
// before now.
func seedAuditRow(t *testing.T, pool *pgxpool.Pool, user objectids.UserID, method, route string, status int, ageDays int, administration bool) {
	t.Helper()
	var acting any
	if administration {
		acting = []string{registry.RoleAdmin}
	}
	if _, err := pool.Exec(t.Context(), `
INSERT INTO centry.audit_events
    (timestamp, user_guid, event_type, action, http_method, http_route, status_code, acting_roles)
VALUES (now() - make_interval(days => $1), $2, 'api', $3 || ' ' || $4, $3, $4, $5, $6)`,
		ageDays, user, method, route, status, acting); err != nil {
		t.Fatalf("seed an audit row: %v", err)
	}
}

func readSuggestion(t *testing.T, pool *pgxpool.Pool, reader objectids.UserID, subject objectids.UserID) suggestionView {
	t.Helper()
	pass := func(next http.Handler) http.Handler { return next }
	router := chi.NewRouter()
	console.NewSuggestionHandler(console.NewPostgresSuggestions(pool)).Register(router, pass)
	rec := call(t, router, auth.User{ID: reader.String()}, http.MethodGet,
		"/access/roles/"+subject.String()+"/suggestion", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("suggestion of %s: %d %s", subject, rec.Code, rec.Body)
	}
	var view suggestionView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestTheSuggestionReadsTheRecentAdministrationRows(t *testing.T) {
	pool := newRequestDatabase(t)
	auditor, _ := seedAccount(t, pool, registry.RoleSecurityAuditor)

	t.Run("only LLM routes", func(t *testing.T) {
		person, _ := seedAccount(t, pool, registry.RoleAdmin)
		seedAuditRow(t, pool, person, "POST", "/api/v2/console/gateway/providers", 201, 1, true)
		seedAuditRow(t, pool, person, "DELETE", "/api/v2/console/gateway/providers/{configID}", 204, 10, true)
		// Not counted: a refusal, a row outside the period, a row that did
		// not resolve the administration mode.
		seedAuditRow(t, pool, person, "PUT", registry.IdentityProviderSavePattern, 403, 1, true)
		seedAuditRow(t, pool, person, "PUT", registry.IdentityProviderSavePattern, 200, 120, true)
		seedAuditRow(t, pool, person, "PUT", registry.IdentityProviderSavePattern, 200, 1, false)
		got := readSuggestion(t, pool, auditor, person)
		if got.State != registry.SuggestionCovered || got.Actions != 2 ||
			len(got.Roles) != 1 || got.Roles[0].Name != registry.RoleLLMManager {
			t.Fatalf("got %+v, want covered by llm_manager on 2 actions", got)
		}
	})

	t.Run("an identity provider edit too", func(t *testing.T) {
		person, _ := seedAccount(t, pool, registry.RoleAdmin)
		seedAuditRow(t, pool, person, "POST", "/api/v2/console/gateway/providers", 201, 1, true)
		seedAuditRow(t, pool, person, "PUT", registry.IdentityProviderSavePattern, 200, 2, true)
		got := readSuggestion(t, pool, auditor, person)
		if got.State != registry.SuggestionNotCovered || len(got.Roles) != 0 {
			t.Fatalf("got %+v, want not covered", got)
		}
		if len(got.Outside) != 1 || got.Outside[0].Route != registry.IdentityProviderSavePattern ||
			got.Outside[0].Method != "PUT" {
			t.Fatalf("outside = %+v, want the identity provider save named", got.Outside)
		}
	})

	t.Run("no rows", func(t *testing.T) {
		person, _ := seedAccount(t, pool, registry.RoleAdmin)
		got := readSuggestion(t, pool, auditor, person)
		if got.State != registry.SuggestionNoActions || got.Actions != 0 || len(got.Roles) != 0 ||
			got.Truncated {
			t.Fatalf("got %+v, want the empty answer", got)
		}
	})

	t.Run("more rows than the cap", func(t *testing.T) {
		person, _ := seedAccount(t, pool, registry.RoleAdmin)
		if _, err := pool.Exec(t.Context(), `
INSERT INTO centry.audit_events
    (timestamp, user_guid, event_type, action, http_method, http_route, status_code, acting_roles)
SELECT now() - make_interval(secs => n), $1, 'api', 'POST /api/v2/console/gateway/providers',
       'POST', '/api/v2/console/gateway/providers', 201, ARRAY['admin']
FROM generate_series(1, 5001) AS n`, person); err != nil {
			t.Fatal(err)
		}
		got := readSuggestion(t, pool, auditor, person)
		if !got.Truncated || got.Actions != 5000 {
			t.Fatalf("got truncated=%v actions=%d, want the latest 5000 and truncated", got.Truncated, got.Actions)
		}
	})

	t.Run("an unknown route is listed", func(t *testing.T) {
		person, _ := seedAccount(t, pool, registry.RoleAdmin)
		seedAuditRow(t, pool, person, "POST", "/api/v2/console/no_such_route", 200, 1, true)
		got := readSuggestion(t, pool, auditor, person)
		if got.State != registry.SuggestionUnresolved || len(got.Unknown) != 1 || got.Actions != 1 {
			t.Fatalf("got %+v, want the unknown action listed", got)
		}
	})
}

func TestTheSuggestionOfAnUnknownPersonIs404(t *testing.T) {
	pool := newRequestDatabase(t)
	pass := func(next http.Handler) http.Handler { return next }
	router := chi.NewRouter()
	console.NewSuggestionHandler(console.NewPostgresSuggestions(pool)).Register(router, pass)
	rec := call(t, router, auth.User{ID: objectids.UserIDFromTestNumber(1).String()}, http.MethodGet, "/access/roles/987654321/suggestion", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
