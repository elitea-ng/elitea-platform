package eliteacore

// The Audit Trail export without a database (ADR-0058 E5.17, issue 2419): the
// rows come back as CSV and JSON, the export's own audit row carries the
// format, the count and the filter summary and no row content, a failed audit
// row refuses the export with no body, and the route's gate refuses a caller
// without models.admin.audit_trail.view. The SQL is
// audit_export_postgres_integration_test.go.

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const auditExportTarget = "/elitea_core/audit_export/administration"

func exportSpans() []auditSpan {
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	email := "ada@autotest.local"
	formula := "=HYPERLINK(\"x\")"
	user := int64(7)
	trace := "4bf92f3577b34da6a3ce929d0e0e4736"
	return []auditSpan{
		{ID: 91, Timestamp: &at, UserID: &user, UserEmail: &email, EventType: "api", Action: "legal_hold.create", TraceID: &trace},
		{ID: 92, Timestamp: &at, UserID: &user, UserEmail: &email, EventType: "api", Action: "x", EntityName: &formula, TraceID: &trace},
	}
}

type exportFixture struct {
	spans    []auditSpan
	requests []auditExportRequest
	records  []auditExportRecord
	recErr   error
}

func (f *exportFixture) handler(limit int) *Handler {
	h := &Handler{auditExportCap: limit}
	h.auditExportRead = func(_ context.Context, request auditExportRequest, before func(int64) error, emit func(auditSpan) error) error {
		f.requests = append(f.requests, request)
		if err := before(int64(len(f.spans))); err != nil {
			return err
		}
		for i, span := range f.spans {
			if i >= request.limit {
				break
			}
			if err := emit(span); err != nil {
				return err
			}
		}
		return nil
	}
	h.auditExportRecord = func(_ context.Context, record auditExportRecord) error {
		f.records = append(f.records, record)
		return f.recErr
	}
	return h
}

func exportRequest(t *testing.T, h *Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Get(auditExportTarget, h.AuditExport)
	request := httptest.NewRequest(http.MethodGet, auditExportTarget+"?"+query, nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "3", UserID: "3", Email: "auditor@autotest.local"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestAuditExportAnswersCSVWithTheFilteredRowsAndAuditsIt(t *testing.T) {
	f := &exportFixture{spans: exportSpans()}
	recorder := exportRequest(t, f.handler(0), "format=csv&trace_id=4bf92f3577b34da6a3ce929d0e0e4736&search=ada@autotest.local&tab=user")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/csv") {
		t.Errorf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Errorf("Content-Disposition = %q", got)
	}
	if recorder.Header().Get(AuditExportRowsHeader) != "2" || recorder.Header().Get(AuditExportTruncatedHeader) != "false" {
		t.Errorf("headers = %v", recorder.Header())
	}
	records, err := csv.NewReader(strings.NewReader(recorder.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse the CSV: %v", err)
	}
	if len(records) != 3 || strings.Join(records[0], ",") != strings.Join(auditExportColumns, ",") {
		t.Fatalf("CSV = %v", records)
	}
	if records[1][0] != "91" || records[1][3] != "ada@autotest.local" {
		t.Errorf("first row = %v", records[1])
	}
	if got := records[2][12]; got != `'=HYPERLINK("x")` {
		t.Errorf("a formula cell was written as %q, want it neutralised", got)
	}

	// The filters reached the read as parsed.
	if len(f.requests) != 1 || f.requests[0].filters.traceID != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		f.requests[0].filters.search != "ada@autotest.local" || f.requests[0].limit != auditExportDefaultCap {
		t.Fatalf("requests = %+v", f.requests)
	}
	// One audit row: format, count, filters; never row content or the search text.
	if len(f.records) != 1 {
		t.Fatalf("records = %+v", f.records)
	}
	record := f.records[0]
	if record.Format != "csv" || record.Rows != 2 || record.Total != 2 || record.Truncated || record.UserID != 3 {
		t.Errorf("record = %+v", record)
	}
	name := auditExportEntityName(record)
	for _, want := range []string{"csv, 2 rows", "trace_id=4bf92f3577b34da6a3ce929d0e0e4736", "tab=user", "search"} {
		if !strings.Contains(name, want) {
			t.Errorf("entity name %q lacks %q", name, want)
		}
	}
	for _, never := range []string{"ada@autotest.local", "legal_hold.create", "HYPERLINK"} {
		if strings.Contains(name, never) {
			t.Errorf("entity name %q carries %q", name, never)
		}
	}
}

func TestAuditExportAnswersJSONAsAnArray(t *testing.T) {
	f := &exportFixture{spans: exportSpans()}
	recorder := exportRequest(t, f.handler(0), "format=json")
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status = %d, type %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	var rows []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode: %v (%s)", err, recorder.Body.String())
	}
	if len(rows) != 2 || rows[0]["id"] != float64(91) || rows[1]["entity_name"] != `=HYPERLINK("x")` {
		t.Fatalf("rows = %v", rows)
	}
	if len(f.records) != 1 || f.records[0].Format != "json" {
		t.Fatalf("records = %+v", f.records)
	}
}

func TestAuditExportSaysWhenTheCapCutIt(t *testing.T) {
	f := &exportFixture{spans: exportSpans()}
	recorder := exportRequest(t, f.handler(1), "format=json")
	if recorder.Header().Get(AuditExportTruncatedHeader) != "true" || recorder.Header().Get(AuditExportTotalHeader) != "2" ||
		recorder.Header().Get(AuditExportRowsHeader) != "1" {
		t.Fatalf("headers = %v", recorder.Header())
	}
	var rows []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v (%v)", rows, err)
	}
	if record := f.records[0]; !record.Truncated || record.Rows != 1 || record.Total != 2 {
		t.Fatalf("record = %+v", record)
	}
}

func TestAuditExportIsRefusedWhenItsAuditRowCannotBeWritten(t *testing.T) {
	f := &exportFixture{spans: exportSpans(), recErr: errors.New("database is read-only")}
	recorder := exportRequest(t, f.handler(0), "format=csv")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
	body := recorder.Body.String()
	if strings.Contains(body, "ada@autotest.local") || strings.Contains(body, "id,timestamp") {
		t.Fatalf("a refused export sent rows: %s", body)
	}
	if recorder.Header().Get("Content-Disposition") != "" || recorder.Header().Get(AuditExportRowsHeader) != "" {
		t.Fatalf("a refused export sent export headers: %v", recorder.Header())
	}
}

func TestAuditExportRefusesAnUnknownFormatOrView(t *testing.T) {
	for _, query := range []string{"format=xlsx", "view=heatmap", "date_from=2026-03-05&date_to=2026-03-04"} {
		f := &exportFixture{spans: exportSpans()}
		if recorder := exportRequest(t, f.handler(0), query); recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", query, recorder.Code)
		}
		if len(f.records) != 0 {
			t.Errorf("%s: a refused request was audited", query)
		}
	}
}

// gateResolver resolves the administration mode to a fixed set.
type gateResolver struct{ permissions []string }

func (g gateResolver) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{UserID: 3, Permissions: g.permissions}, nil
}

// The route takes the gate of the reads (internal/api/router.go): a caller
// without models.admin.audit_trail.view gets 403 and nothing is read or
// audited.
func TestAuditExportNeedsTheAuditTrailPermission(t *testing.T) {
	for name, want := range map[string]struct {
		permissions []string
		status      int
	}{
		"without": {[]string{adminaccess.SecuritySignalsView}, http.StatusForbidden},
		"with":    {[]string{adminaccess.ModelsAdminAuditTrailView}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			f := &exportFixture{spans: exportSpans()}
			router := chi.NewRouter()
			router.With(middleware.RequireCentralPermissions(gateResolver{want.permissions},
				auth.PermissionModeAdministration, adminaccess.ModelsAdminAuditTrailView)).
				Get(auditExportTarget, f.handler(0).AuditExport)
			request := httptest.NewRequest(http.MethodGet, auditExportTarget+"?format=csv", nil)
			request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "3", UserID: "3"}))
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if recorder.Code != want.status {
				t.Fatalf("status = %d, want %d", recorder.Code, want.status)
			}
			if want.status == http.StatusForbidden && (len(f.requests) != 0 || len(f.records) != 0) {
				t.Fatal("a refused caller reached the read or the audit row")
			}
		})
	}
}
