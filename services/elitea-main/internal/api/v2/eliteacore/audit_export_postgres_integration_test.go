package eliteacore_test

// The Audit Trail export against PostgreSQL (ADR-0058 E5.17, issue 2419):
// seeded rows of two traces; a trace filter exports only that trace's rows;
// the e-mail is resolved as the span listing resolves it (the account's
// current address, not the stored copy); a formula cell is neutralised; the
// row cap cuts the file and says so; and the export's own audit row lands in
// centry.audit_events, outside the file it describes.
//
// Skipped without ELITEA_TEST_DATABASE_URL, like every other
// *_postgres_integration_test.go in this service.

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const exportPath = "/elitea_core/audit_export/administration"

func exportRouter(handler *eliteacore.Handler) chi.Router {
	router := auditRouter(handler)
	router.Get(exportPath, handler.AuditExport)
	return router
}

func exportCSV(t *testing.T, router chi.Router, query string) (*httptest.ResponseRecorder, [][]string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, exportPath+"?format=csv&"+query, nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(),
		auth.User{ID: objectids.UserIDFromTestNumber(4).String(), UserID: objectids.UserIDFromTestNumber(4).String(), Email: "auditor@autotest.local"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("export %q = %d: %s", query, recorder.Code, recorder.Body.String())
	}
	records, err := csv.NewReader(strings.NewReader(recorder.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse the CSV: %v", err)
	}
	return recorder, records
}

func seedTwoTraces(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "list_agents", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 12, traceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", spanID: "a1"},
		{offset: time.Second, eventType: "api", action: "=cmd|' /C calc'!A0", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 30, traceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", spanID: "a2", parentSpan: "a1"},
		{offset: time.Minute, eventType: "api", action: "update_role", userEmail: "bo@autotest.local",
			projectID: 2, statusCode: 200, durationMS: 8, traceID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", spanID: "b1"},
	})
}

func TestAuditExportHandsOverExactlyTheFilteredRows(t *testing.T) {
	pool := newAuditPool(t)
	seedTwoTraces(t, pool)
	// The account's address changed after the rows were written: the export,
	// like the listing, shows the current one.
	if _, err := pool.Exec(context.Background(),
		`UPDATE public.auth_core__user SET email = 'ada.lovelace@autotest.local' WHERE email = 'ada@autotest.local'`); err != nil {
		t.Fatal(err)
	}
	router := exportRouter(eliteacore.NewHandler(pool))

	recorder, records := exportCSV(t, router, "trace_id=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&sort_order=asc")
	if len(records) != 3 {
		t.Fatalf("exported %d lines, want the header and the trace's 2 rows: %v", len(records), records)
	}
	if recorder.Header().Get(eliteacore.AuditExportRowsHeader) != "2" ||
		recorder.Header().Get(eliteacore.AuditExportTruncatedHeader) != "false" {
		t.Fatalf("headers = %v", recorder.Header())
	}
	listing := readSpans(t, router, "trace_id=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&sort_order=asc")
	for i, row := range records[1:] {
		if row[15] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Errorf("row %d is of trace %q", i, row[15])
		}
		if want := listing.Rows[i].UserEmail; want == nil || row[3] != *want || row[3] != "ada.lovelace@autotest.local" {
			t.Errorf("row %d e-mail = %q, the listing says %v", i, row[3], want)
		}
	}
	if got := records[2][6]; got != "'=cmd|' /C calc'!A0" {
		t.Errorf("the formula action was exported as %q, want it neutralised", got)
	}

	// The export's own row: written, with the count and the filter, and not
	// in the file it describes.
	var action, entityName string
	if err := pool.QueryRow(context.Background(), `
SELECT action, entity_name FROM centry.audit_events WHERE action = $1 ORDER BY id DESC LIMIT 1`,
		eliteacore.AuditExportAction).Scan(&action, &entityName); err != nil {
		t.Fatalf("the export wrote no audit row: %v", err)
	}
	if !strings.Contains(entityName, "csv, 2 rows") || !strings.Contains(entityName, "trace_id=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Errorf("the audit row's entity name is %q", entityName)
	}
	if strings.Contains(entityName, "autotest.local") {
		t.Errorf("the audit row carries an address: %q", entityName)
	}
	for _, row := range records[1:] {
		if row[6] == eliteacore.AuditExportAction {
			t.Error("the export holds its own audit row")
		}
	}
}

func TestAuditExportCutsAtTheCapAndSaysSo(t *testing.T) {
	pool := newAuditPool(t)
	seedTwoTraces(t, pool)
	handler := eliteacore.NewHandler(pool)
	handler.SetAuditExportCapForTest(2)
	recorder, records := exportCSV(t, exportRouter(handler), "event_type=api")
	if len(records) != 3 {
		t.Fatalf("exported %d lines, want the header and 2 rows", len(records))
	}
	if recorder.Header().Get(eliteacore.AuditExportTruncatedHeader) != "true" ||
		recorder.Header().Get(eliteacore.AuditExportTotalHeader) != "3" ||
		recorder.Header().Get(eliteacore.AuditExportRowsHeader) != "2" {
		t.Fatalf("headers = %v", recorder.Header())
	}
}

// view=traces applies the duration filters to the whole trace, as the trace
// listing does: trace a lasts 1.03 s end to end though no span of it does.
func TestAuditExportTraceViewFiltersTheTraceDuration(t *testing.T) {
	pool := newAuditPool(t)
	seedTwoTraces(t, pool)
	router := exportRouter(eliteacore.NewHandler(pool))

	_, traces := exportCSV(t, router, "view=traces&duration_min=1000")
	if len(traces) != 3 || traces[1][15] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || traces[2][15] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("trace view export = %v, want trace a's two rows", traces)
	}
	if _, spans := exportCSV(t, router, "duration_min=1000"); len(spans) != 1 {
		t.Fatalf("span view export = %v, want no row (no span lasts 1 s)", spans)
	}
}

// The rows an agent made (ADR-0064 section 5, issue 3818): `via` filters the
// spans, the traces and the export, each row carries what the agent's step
// recorded, and an unknown value is refused rather than read as no rows.
func TestTheAgentFilterKeepsTheRowsAnAgentMade(t *testing.T) {
	pool := newAuditPool(t)
	seedTwoTraces(t, pool)
	at := baseInstant.Add(2 * time.Minute)
	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events
  (timestamp, user_guid, event_type, action, status_code, is_error, trace_id, span_id, via, mcp_client, tool, plan_id, approval_id, critical_apply)
VALUES ($1, '00000000-0000-0000-0000-000000000007', 'api', 'by the client', 200, false, 'cccccccccccccccccccccccccccccccc', 'c1', 'mcp', '=Claude Code', 'plan_set_budget', 'plan-1', 'approval-1', 'console'),
       ($1, '00000000-0000-0000-0000-000000000007', 'api', 'by the assistant', 200, false, 'dddddddddddddddddddddddddddddddd', 'd1', 'assistant', NULL, 'discard_plan', 'plan-2', NULL, NULL)`, at); err != nil {
		t.Fatal(err)
	}
	router := exportRouter(eliteacore.NewHandler(pool))
	for via, want := range map[string]string{
		"mcp": "by the client", "assistant": "by the assistant", "any_agent": "by the assistant,by the client", "": "4+",
	} {
		window := "date_from=2026-03-01T00:00:00Z&date_to=2026-04-01T00:00:00Z&sort_by=action&sort_order=asc&via=" + via
		var actions []string
		for _, row := range readSpans(t, router, window).Rows {
			actions = append(actions, row.Action)
		}
		if got := strings.Join(actions, ","); via != "" && got != want {
			t.Errorf("via=%q lists %q, want %q", via, got, want)
		} else if via == "" && len(actions) != 5 {
			t.Errorf("no filter lists %d rows, want 5", len(actions))
		}
		traces := auditGet(t, router, "/elitea_core/audit_traces/administration?date_from=2026-03-01T00:00:00Z&date_to=2026-04-01T00:00:00Z&via="+via)
		wantTraces := map[string]string{"mcp": `"total":1`, "assistant": `"total":1`, "any_agent": `"total":2`, "": `"total":4`}[via]
		if !strings.Contains(traces.Body.String(), wantTraces) {
			t.Errorf("via=%q traces = %s, want %s", via, traces.Body.String(), wantTraces)
		}
	}
	for _, path := range []string{"audit", "audit_traces", "audit_export", "audit_heatmap", "audit_trace_heatmap"} {
		response := auditGet(t, router, "/elitea_core/"+path+"/administration?via=robot&date_from=2020-01-01&date_to=2030-01-01")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "audit.via_unknown") {
			t.Errorf("%s with an unknown via = %d %s", path, response.Code, response.Body.String())
		}
	}

	body := auditGet(t, router, "/elitea_core/audit/administration?date_from=2026-03-01T00:00:00Z&date_to=2026-04-01T00:00:00Z&via=mcp").Body.String()
	for _, field := range []string{`"via":"mcp"`, `"mcp_client":"=Claude Code"`, `"tool":"plan_set_budget"`, `"plan_id":"plan-1"`,
		`"approval_id":"approval-1"`, `"critical_apply":"console"`} {
		if !strings.Contains(body, field) {
			t.Errorf("the row lacks %s: %s", field, body)
		}
	}
	_, records := exportCSV(t, router, "via=mcp")
	if len(records) != 2 {
		t.Fatalf("the export holds %d lines, want 2", len(records))
	}
	// A client's name is a text cell like any other: a formula is neutralised.
	if got := strings.Join(records[1][len(records[1])-6:], ","); got != "mcp,'=Claude Code,plan_set_budget,plan-1,approval-1,console" {
		t.Errorf("the export's agent fields = %q", got)
	}
	if got := strings.Join(records[0][len(records[0])-6:], ","); got != "via,mcp_client,tool,plan_id,approval_id,critical_apply" {
		t.Errorf("the export's header = %q", got)
	}
	var summary string
	if err := pool.QueryRow(context.Background(), `SELECT entity_name FROM centry.audit_events WHERE action = 'audit.export'`).Scan(&summary); err != nil ||
		!strings.Contains(summary, "via=mcp") {
		t.Errorf("the export's own row = %q (%v)", summary, err)
	}
}
