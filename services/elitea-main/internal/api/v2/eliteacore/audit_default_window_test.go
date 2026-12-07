package eliteacore

// The default window of the Audit Trail listings and the project activity
// read (ADR-0058 E11.6a, issue 2486). No pool: the window is decided before
// any read, and the nil-pool reads answer an empty page.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestDefaultAuditWindowFillsOnlyAnEmptyWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.FixedZone("x", 3600))
	var from, to *time.Time
	window := defaultAuditWindow(&from, &to, now)
	// 12:00 at UTC+1 is 11:00 UTC on 7 December: the window ends at the next
	// UTC midnight, and a later read the same UTC day states the same one.
	if want := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC); from == nil || to == nil || !to.Equal(want) ||
		to.Sub(*from) != auditDefaultWindow {
		t.Fatalf("empty window became %v to %v", from, to)
	}
	var laterFrom, laterTo *time.Time
	if defaultAuditWindow(&laterFrom, &laterTo, now.Add(12*time.Hour)); !laterTo.Equal(*to) || !laterFrom.Equal(*from) {
		t.Fatalf("a later read the same UTC day got %v to %v, want %v to %v", laterFrom, laterTo, from, to)
	}
	if window.DateTo.Location() != time.UTC || !window.DateFrom.Equal(*from) {
		t.Fatalf("the stated window %v to %v is not the applied UTC window", window.DateFrom, window.DateTo)
	}

	given := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	from, to = &given, nil
	window = defaultAuditWindow(&from, &to, now)
	if from != &given || to != nil || window.DateTo != nil || !window.DateFrom.Equal(given) {
		t.Fatalf("a one-sided window was changed: %v to %v", window.DateFrom, window.DateTo)
	}
	from, to = nil, &given
	if window = defaultAuditWindow(&from, &to, now); from != nil || window.DateFrom != nil || !window.DateTo.Equal(given) {
		t.Fatalf("an open start was filled: %v to %v", window.DateFrom, window.DateTo)
	}
}

func TestAuditReadsStateTheirWindow(t *testing.T) {
	handler := NewHandler(nil)
	router := chi.NewRouter()
	router.Get("/elitea_core/audit/{mode}", handler.AuditTrail)
	router.Get("/elitea_core/audit_traces/{mode}", handler.AuditTraces)
	router.Get("/elitea_core/project_user_activity/{mode}", handler.ProjectUserActivity)

	read := func(t *testing.T, target string) (from, to *time.Time) {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status %d (body %s)", target, recorder.Code, recorder.Body.String())
		}
		var body struct {
			DateFrom *time.Time `json:"date_from"`
			DateTo   *time.Time `json:"date_to"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		return body.DateFrom, body.DateTo
	}
	for _, target := range []string{
		"/elitea_core/audit/administration",
		"/elitea_core/audit_traces/administration",
		"/elitea_core/project_user_activity/administration?project_id=3",
	} {
		from, to := read(t, target)
		if from == nil || to == nil || to.Sub(*from) != auditDefaultWindow {
			t.Fatalf("%s without dates: window %v to %v, want 30 days", target, from, to)
		}
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		from, to = read(t, target+sep+"date_from=2025-01-02T03:04:05Z&date_to=2025-02-03T04:05:06Z")
		if from == nil || to == nil || from.UTC().Format(time.RFC3339) != "2025-01-02T03:04:05Z" ||
			to.UTC().Format(time.RFC3339) != "2025-02-03T04:05:06Z" {
			t.Fatalf("%s with dates: window %v to %v, want them unchanged", target, from, to)
		}
	}
}
