package adminaccess_test

// The gate of the narrow role suggestion (ADR-0059 R3.16, issue 2620), on the
// composed production router, and the handler's answer over a fake reader.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/adminsurface"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
)

func TestTheSuggestionNeedsTheAccessReadAndTheAuditTrail(t *testing.T) {
	t.Parallel()
	composed, err := adminsurface.ComposedRouter()
	if err != nil {
		t.Fatal(err)
	}
	opts, err := composed.Options()
	if err != nil {
		t.Fatal(err)
	}
	route := adminsurface.Route{Method: http.MethodGet, Pattern: "/api/v2/console" + v2adminconsole.SuggestionPath}
	variant := adminsurface.Variant{Params: map[string]string{"user_id": "00000000-0000-0000-0000-000000000007"}, OtherModes: []string{}}
	send := func(permissions []string) int {
		t.Helper()
		return adminsurface.Send(composed.Handler, route, variant, opts, permissions).Status
	}
	for name, permissions := range map[string][]string{
		"nothing":               {},
		"the audit trail only":  {registry.ModelsAdminAuditTrailView},
		"the access read only":  {registry.AccessRolesView},
		"the llm manager":       mustSet(t, registry.RoleLLMManager),
		"the project manager":   mustSet(t, registry.RoleProjectAdministrator),
		"the user listing only": {registry.AdminAuthUsers},
	} {
		if status := send(permissions); status != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, status)
		}
	}
	// The security auditor holds both; the test router has no database, so
	// an admitted read answers 5xx.
	if status := send(mustSet(t, registry.RoleSecurityAuditor)); status == http.StatusForbidden || status == http.StatusUnauthorized {
		t.Errorf("security_auditor: %d, want the gates to admit it", status)
	}
}

func mustSet(t *testing.T, role string) []string {
	t.Helper()
	builtIn, ok := registry.LookupBuiltInRole(role)
	if !ok {
		t.Fatalf("no %s role", role)
	}
	return builtIn.Set()
}

type fakeSuggestions struct {
	recent v2adminconsole.RecentActions
	since  time.Time
	limit  int
}

func (f *fakeSuggestions) RecentActions(_ context.Context, _ objectids.UserID, since time.Time, limit int) (v2adminconsole.RecentActions, error) {
	f.since, f.limit = since, limit
	return f.recent, nil
}

func serveSuggestion(t *testing.T, reader v2adminconsole.SuggestionReader, userID string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	v2adminconsole.NewSuggestionHandler(reader).Register(router)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/access/roles/"+userID+"/suggestion", nil))
	return recorder
}

func TestTheSuggestionSaysWhenItIsBasedOnTheLatestRowsOnly(t *testing.T) {
	t.Parallel()
	oldest := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	reader := &fakeSuggestions{recent: v2adminconsole.RecentActions{
		Found: true, Truncated: true, Oldest: &oldest,
		Actions: []registry.RecordedAction{
			{Method: "POST", Route: "/api/v2/console/gateway/providers", Count: 5000},
		},
	}}
	recorder := serveSuggestion(t, reader, "00000000-0000-0000-0000-000000000007")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var body struct {
		State        string     `json:"state"`
		Actions      int        `json:"actions"`
		Truncated    bool       `json:"truncated"`
		RowCap       int        `json:"row_cap"`
		PeriodDays   int        `json:"period_days"`
		OldestAction *time.Time `json:"oldest_action"`
		Roles        []struct {
			Name string `json:"name"`
		} `json:"roles"`
		Unknown []any `json:"unknown"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Truncated || body.RowCap != 5000 || body.Actions != 5000 || body.PeriodDays != 90 {
		t.Fatalf("body = %+v, want a truncated answer over 5000 rows of 90 days", body)
	}
	if body.OldestAction == nil || !body.OldestAction.Equal(oldest) {
		t.Fatalf("oldest_action = %v, want %v", body.OldestAction, oldest)
	}
	if body.State != registry.SuggestionCovered || len(body.Roles) != 1 || body.Roles[0].Name != registry.RoleLLMManager {
		t.Fatalf("body = %+v, want covered by llm_manager", body)
	}
	if body.Unknown == nil {
		t.Fatal("unknown is null, want an empty list")
	}
	if reader.limit != 5000 || time.Since(reader.since) < 89*24*time.Hour {
		t.Fatalf("read limit %d since %v, want 5000 rows of the last 90 days", reader.limit, reader.since)
	}
}

func TestTheSuggestionOfAMissingUserIs404(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"0", "x", "9", "00000000-0000-0000-0000-000000000009"} {
		recorder := serveSuggestion(t, &fakeSuggestions{}, id)
		if recorder.Code != http.StatusNotFound {
			t.Errorf("user %s: %d, want 404", id, recorder.Code)
		}
	}
	if recorder := serveSuggestion(t, nil, "00000000-0000-0000-0000-000000000009"); recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("no reader: %d, want 503", recorder.Code)
	}
}
