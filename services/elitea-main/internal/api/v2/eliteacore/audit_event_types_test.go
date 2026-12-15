package eliteacore

// The event-type read and filter (ADR-0058 E10.8, issue 3646). No pool: the
// read answers the vocabulary without a table, and the filter is refused
// before any read, so a nil pool proves the database is never reached.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

func TestAuditEventTypesAnswersTheVocabularyAndTheLegacyTypes(t *testing.T) {
	recorder := httptest.NewRecorder()
	AuditEventTypes(recorder, httptest.NewRequest(http.MethodGet, "/api/v2/admin/audit/event_types", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		EventTypes []struct {
			EventType string `json:"event_type"`
			Tab       string `json:"tab"`
			LabelKey  string `json:"label_key"`
			Legacy    *bool  `json:"legacy"`
		} `json:"event_types"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %s", recorder.Body.String())
	}
	answered := map[string]string{}
	legacy := map[string]bool{}
	for _, entry := range body.EventTypes {
		if entry.Legacy == nil || entry.LabelKey == "" {
			t.Fatalf("%s: legacy and label_key are always present: %s", entry.EventType, recorder.Body.String())
		}
		answered[entry.EventType] = entry.Tab
		legacy[entry.EventType] = *entry.Legacy
	}
	for _, entry := range audit.EventTypes {
		if tab, ok := answered[entry.Name]; !ok || tab != string(entry.Tab) || legacy[entry.Name] {
			t.Errorf("%s: answered on tab %q (present %v, legacy %v), want tab %s", entry.Name, tab, ok,
				legacy[entry.Name], entry.Tab)
		}
	}
	for _, name := range audit.LegacyEventTypes {
		if answered[name] != string(audit.TabUser) || !legacy[name] {
			t.Errorf("%s: answered on tab %q, legacy %v; want the user tab, legacy", name, answered[name], legacy[name])
		}
	}
	if len(body.EventTypes) != len(audit.EventTypes)+len(audit.LegacyEventTypes) {
		t.Fatalf("%d entries, want %d", len(body.EventTypes), len(audit.EventTypes)+len(audit.LegacyEventTypes))
	}
}

func TestAuditReadsRefuseAnUnknownEventType(t *testing.T) {
	handler := NewHandler(nil)
	router := chi.NewRouter()
	router.Get("/elitea_core/audit/{mode}", handler.AuditTrail)
	router.Get("/elitea_core/audit_traces/{mode}", handler.AuditTraces)
	router.Get("/elitea_core/audit_heatmap/{mode}", handler.AuditHeatmap)
	router.Get("/elitea_core/audit_trace_heatmap/{mode}", handler.AuditTraceHeatmap)
	router.Get("/elitea_core/audit_export/administration", handler.AuditExport)

	for _, query := range []string{
		"event_type=retentoin",
		"event_type=retention,nope",
		"event_type=retention&event_type=nope",
		"event_type=RETENTION",
		"tab=user&event_type=audit",
	} {
		for _, path := range []string{
			"/elitea_core/audit/administration",
			"/elitea_core/audit_traces/administration",
			"/elitea_core/audit_heatmap/administration",
			"/elitea_core/audit_trace_heatmap/administration",
			"/elitea_core/audit_export/administration",
		} {
			target := path + "?" + query
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
			if recorder.Code != http.StatusBadRequest ||
				!strings.Contains(recorder.Body.String(), "audit.event_type_unknown") {
				t.Errorf("%s: status %d body %s, want 400 audit.event_type_unknown", target, recorder.Code,
					recorder.Body.String())
			}
		}
	}
}

// Every type the read answers, legacy ones included, passes the filter's
// check, one by one, comma-joined and repeated.
func TestAuditFilterAcceptsEveryAnsweredType(t *testing.T) {
	var names []string
	for _, entry := range audit.Vocabulary() {
		names = append(names, entry.EventType)
		if !filterableEventTypes([]string{entry.EventType}) {
			t.Errorf("%s is refused", entry.EventType)
		}
	}
	joined := splitEventTypes([]string{strings.Join(names, ",")})
	if !reflect.DeepEqual(joined, names) || !filterableEventTypes(joined) {
		t.Fatalf("comma-joined: %v", joined)
	}
	repeated := splitEventTypes([]string{"retention", " legal_hold , session", ""})
	if !reflect.DeepEqual(repeated, []string{"retention", "legal_hold", "session"}) {
		t.Fatalf("repeated: %v", repeated)
	}
	if splitEventTypes(nil) != nil || splitEventTypes([]string{""}) != nil {
		t.Fatal("no event_type is no filter")
	}
}
