package eliteacore_test

// The Audit Trail reads answer the shape their v2.yaml examples show
// (ADR-0058 E10.5a, issue 2477). The rows are seeded with the columns each
// writer fills: the browser session relay (internal/auth/browsersession,
// relaySQL: no HTTP fields, the plane and provider in entity_name), the API
// middleware with a legal hold annotation (internal/audit, PostgresRecorder),
// a relay row stored before shared 0301 with no trace id, and a row of a
// person whose account no longer exists. Each answer must validate against
// the operation's 200 schema and carry exactly the keys of its example.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

func seedWriterShapedAuditRows(t *testing.T, pool *pgxpool.Pool) (live, deleted objectids.UserID) {
	t.Helper()
	ctx := context.Background()
	live = seedAccount(t, pool, "ana.lopez@example.com")
	// 31 names no account: a person deleted since the row was written.
	deleted = objectids.UserIDFromTestNumber(31)

	statements := []struct {
		sql  string
		args []any
		// old marks a row from before shared 0301: today's trigger would give it
		// the trace id that it never had.
		old bool
	}{
		// The session relay: a start, traced as shared 0301's trigger
		// traces a row inserted without ids.
		{`INSERT INTO centry.audit_events
		    (timestamp, user_guid, user_email, project_guid, event_type, action, is_error, duration_ms,
		     entity_type, entity_id, entity_name, trace_id, span_id)
		  VALUES ($1, $2, 'ana.lopez@example.com', NULL, 'session', 'session.start', FALSE, 0,
		     'browser_session', 1001, 'provider=oidc idp=corporate_sso',
		     '0e6f1d2c9a8b47e5b3c4d5e6f7a8b9c0', '7d3e2f1a0b9c8d7e')`,
			[]any{baseInstant.Add(4 * time.Minute), live}, false},
		// The relay before shared 0301: no trace id at all.
		{`INSERT INTO centry.audit_events
		    (timestamp, user_guid, user_email, project_guid, event_type, action, is_error, duration_ms,
		     entity_type, entity_id, entity_name)
		  VALUES ($1, $2, 'ana.lopez@example.com', NULL, 'session', 'session.logout', FALSE, 5412000,
		     'browser_session', 1000, 'provider=saml idp=partner_saml')`,
			[]any{baseInstant.Add(time.Minute), live}, true},
		// The API middleware with the legal hold annotation.
		{`INSERT INTO centry.audit_events
		    (timestamp, user_guid, user_email, project_guid, event_type, action, http_method, http_route,
		     status_code, duration_ms, is_error, entity_type, entity_id, entity_name, trace_id, span_id)
		  VALUES ($1, $2, 'ana.lopez@example.com', '00000000-0000-0000-0000-000000000042', 'legal_hold', 'legal_hold.create', 'POST',
		     '/api/v2/console/legal_holds', 201, 18.4, FALSE, 'legal_hold', 5, 'project 42',
		     '4bf92f3577b34da6a3ce929d0e0e4736', '00f067aa0ba902b7')`,
			[]any{baseInstant.Add(2 * time.Minute), live}, false},
		// A refused release by a person whose account is gone.
		{`INSERT INTO centry.audit_events
		    (timestamp, user_guid, user_email, project_guid, event_type, action, http_method, http_route,
		     status_code, duration_ms, is_error, entity_type, entity_id, trace_id, span_id)
		  VALUES ($1, $2, 'gone@example.com', '00000000-0000-0000-0000-000000000042', 'legal_hold', 'legal_hold.release', 'POST',
		     '/api/v2/console/legal_holds/{id}/release', 404, 4.2, TRUE, 'legal_hold', 9,
		     'a1b2c3d4e5f60718293a4b5c6d7e8f90', '1a2b3c4d5e6f7081')`,
			[]any{baseInstant.Add(3 * time.Minute), deleted}, false},
	}
	for _, statement := range statements {
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if statement.old {
				if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, statement.sql, statement.args...)
			return err
		})
		if err != nil {
			t.Fatalf("seed a writer-shaped audit row: %v", err)
		}
	}
	return live, deleted
}

func TestAuditReadsAnswerTheShapeOfTheirContractExamples(t *testing.T) {
	pool := newAuditPool(t)
	handler := eliteacore.NewHandler(pool)
	router := auditRouter(handler)
	router.Get("/elitea_core/project_user_activity/{mode}", handler.ProjectUserActivity)
	live, deleted := seedWriterShapedAuditRows(t, pool)
	contracts := loadAuditReadContracts(t)

	from := baseInstant.Format(time.RFC3339)
	to := baseInstant.Add(5 * time.Minute).Format(time.RFC3339)
	// The fixtures sit at baseInstant, outside the reads' 30-day default
	// window; this test is about the answer's shape, so it names the window.
	window := "date_from=" + from + "&date_to=" + to
	queries := map[string]string{
		"listAuditSpans":          "?limit=50&" + window,
		"listAuditTraces":         "?limit=50&" + window,
		"getAuditSpanHeatmap":     "?date_from=" + from + "&date_to=" + to,
		"getAuditTraceHeatmap":    "?date_from=" + from + "&date_to=" + to,
		"listProjectUserActivity": "?project_id=" + projectOf(42).String() + "&" + window,
	}
	bodies := map[string]map[string]any{}
	for operationID, path := range auditReadOperations {
		body := readContractBody(t, router, path+queries[operationID])
		contract := contracts[operationID]
		if err := contract.schema.VisitJSON(body); err != nil {
			t.Errorf("%s: the handler's answer does not match its schema: %v", operationID, err)
		}
		for name, example := range contract.examples {
			sameKeys(t, operationID+"/"+name, example, body)
		}
		bodies[operationID] = body
	}

	// The deleted person: the id, and no email, in each read that names them.
	spans := contractRows(t, bodies["listAuditSpans"])
	traces := contractRows(t, bodies["listAuditTraces"])
	activity := contractRows(t, bodies["listProjectUserActivity"])
	if len(spans) != 4 || len(traces) != 4 || len(activity) != 2 {
		t.Fatalf("rows: %d spans, %d traces, %d activity; want 4, 4, 2", len(spans), len(traces), len(activity))
	}
	for name, rows := range map[string][]map[string]any{"spans": spans, "traces": traces, "activity": activity} {
		var sawDeleted, sawLive bool
		for _, row := range rows {
			switch row["user_id"] {
			case deleted.String():
				sawDeleted = true
				if row["user_email"] != nil {
					t.Errorf("%s: the deleted person's row carries an email", name)
				}
			case live.String():
				sawLive = true
				if row["user_email"] != "ana.lopez@example.com" {
					t.Errorf("%s: the live person's email is %v", name, row["user_email"])
				}
			}
		}
		if !sawDeleted || !sawLive {
			t.Errorf("%s: deleted person %v, live person %v; want both named by user_id", name, sawDeleted, sawLive)
		}
	}
	var untraced bool
	for _, row := range spans {
		if row["trace_id"] == nil {
			untraced = true
			if row["event_type"] != "session" || row["http_method"] != nil || row["tool_name"] != nil {
				t.Errorf("the untraced relay row reads back as %v", row)
			}
		}
	}
	if !untraced {
		t.Error("the row stored without a trace id is missing from the span read")
	}
}

func readContractBody(t *testing.T, router chi.Router, target string) map[string]any {
	t.Helper()
	recorder := auditGet(t, router, target)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", target, recorder.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	return body
}

func contractRows(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	list, _ := body["rows"].([]any)
	rows := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("a row is %T, not an object", item)
		}
		rows = append(rows, row)
	}
	return rows
}
