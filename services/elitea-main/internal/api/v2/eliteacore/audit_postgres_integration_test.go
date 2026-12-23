package eliteacore_test

// Unit A14 acceptance for the admin audit-trail READ surface (issue #200).
//
// The defect class here is not "the endpoint answers the wrong status". Two of
// these four routes already answered 200 before this unit — with an empty array
// and the request discarded. So a status assertion proves nothing, and neither
// does "the body has a `rows` key". Every case below seeds KNOWN rows and
// asserts the endpoint's answer against them: which rows come back, in which
// order, how many, and under which bucket.
//
// The two aggregation defects worth naming, both of which a "does it 200?" test
// passes straight through:
//
//   - ROW MULTIPLICATION. The trace listing joins the events table back onto
//     its own aggregate to resolve each trace's root span. If that join were a
//     plain LEFT JOIN, a trace with two parentless spans would occupy two rows
//     while the separate COUNT reported one — exactly what the admin user
//     listing did before A14. `TestAuditTracesDoNotMultiplyOnMultipleRootSpans`
//     is the guard.
//   - COUNTING SPANS AS TRACES. The trace heatmap must count traces; the span
//     heatmap must count spans. Seeded so the two answers CANNOT coincide.
//
// Requires a PostgreSQL to create an isolated database in; skipped otherwise,
// like every other *_postgres_integration_test.go in this service.
//
// No test prints a seeded row's contents on failure beyond the ids and counts
// under assertion — audit records are sensitive even when synthetic.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

/* ── harness ───────────────────────────────────────────────────────────── */

type auditSpanRow struct {
	ID         int64    `json:"id"`
	Timestamp  *string  `json:"timestamp"`
	UserID     *int64   `json:"user_id"`
	UserEmail  *string  `json:"user_email"`
	ProjectID  *int64   `json:"project_id"`
	EventType  string   `json:"event_type"`
	Action     string   `json:"action"`
	StatusCode *int32   `json:"status_code"`
	DurationMS *float64 `json:"duration_ms"`
	IsError    bool     `json:"is_error"`
	TraceID    *string  `json:"trace_id"`
	ToolName   *string  `json:"tool_name"`
}

type auditSpanListing struct {
	Rows        []auditSpanRow `json:"rows"`
	Total       int            `json:"total"`
	TotalCapped bool           `json:"total_capped"`
	NextCursor  *string        `json:"next_cursor"`
}

type auditTraceRow struct {
	TraceID       string   `json:"trace_id"`
	StartTime     *string  `json:"start_time"`
	DurationMS    *float64 `json:"duration_ms"`
	SpanCount     int64    `json:"span_count"`
	ErrorCount    int64    `json:"error_count"`
	HasError      bool     `json:"has_error"`
	UserID        *int64   `json:"user_id"`
	UserEmail     *string  `json:"user_email"`
	EventTypes    []string `json:"event_types"`
	RootAction    *string  `json:"root_action"`
	RootEventType *string  `json:"root_event_type"`
}

type auditTraceListing struct {
	Rows  []auditTraceRow `json:"rows"`
	Total int             `json:"total"`
}

type heatmapPoint struct {
	X int64 `json:"x"`
	// `y` is null for a bucket with no events, which is NOT the same as zero:
	// the client renders null as an empty cell.
	Y *int64 `json:"y"`
}

type heatmapSeries struct {
	ID   string         `json:"id"`
	Data []heatmapPoint `json:"data"`
}

type heatmapBody struct {
	Data     []heatmapSeries `json:"data"`
	Metadata struct {
		IntervalSeconds int64  `json:"interval_seconds"`
		IntervalLabel   string `json:"interval_label"`
		TotalEvents     int64  `json:"total_events"`
		TotalTraces     int64  `json:"total_traces"`
		BucketCount     int    `json:"bucket_count"`
		RangeSeconds    int64  `json:"range_seconds"`
	} `json:"metadata"`
}

// auditRouter mounts the four routes exactly as internal/api/router.go does,
// minus the route-level permission middleware (`TestRequireCentralPermissions*`
// in internal/api/middleware covers that layer on its own).
func auditRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Get("/elitea_core/audit/{mode}", handler.AuditTrail)
	router.Get("/elitea_core/audit_heatmap/{mode}", handler.AuditHeatmap)
	router.Get("/elitea_core/audit_traces/{mode}", handler.AuditTraces)
	router.Get("/elitea_core/audit_trace_heatmap/{mode}", handler.AuditTraceHeatmap)
	return router
}

func auditGet(t *testing.T, router chi.Router, target string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func decodeOK[T any](t *testing.T, recorder *httptest.ResponseRecorder, what string) T {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s status = %d, want 200 (body %s)", what, recorder.Code, recorder.Body.String())
	}
	var decoded T
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s body: %v", what, err)
	}
	return decoded
}

// withSeedWindow adds a window around every seeded row when the query names
// no date: the reads default to the last 30 days (ADR-0058 E11.6a) and the
// fixtures are anchored at baseInstant, months ago. The default window has
// its own tests, which call auditGet directly.
func withSeedWindow(query string) string {
	if strings.Contains(query, "date_from=") || strings.Contains(query, "date_to=") {
		return query
	}
	window := "date_from=2000-01-01&date_to=2100-01-01"
	if query == "" {
		return window
	}
	return query + "&" + window
}

func readSpans(t *testing.T, router chi.Router, query string) auditSpanListing {
	t.Helper()
	return decodeOK[auditSpanListing](t, auditGet(t, router, "/elitea_core/audit/administration?"+withSeedWindow(query)), "GET audit")
}

func readTraces(t *testing.T, router chi.Router, query string) auditTraceListing {
	t.Helper()
	return decodeOK[auditTraceListing](t, auditGet(t, router, "/elitea_core/audit_traces/administration?"+withSeedWindow(query)), "GET audit_traces")
}

/* ── fixture ───────────────────────────────────────────────────────────── */

// baseInstant anchors every seeded row. Fixed rather than relative to now(), so
// the bucket boundaries a heatmap assertion depends on cannot shift under a
// test that happens to run at a minute boundary.
var baseInstant = time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)

type seedSpan struct {
	offset     time.Duration
	eventType  string
	action     string
	userEmail  string
	projectID  int64
	statusCode int32
	durationMS float64
	isError    bool
	traceID    string
	spanID     string
	parentSpan string
	toolName   string
}

// seedAccount is the id of the account with this email, created on first use.
// The reads resolve a row's email from the account its user id names
// (ADR-0058 E11.1a), so a seeded row's email is its account's.
func seedAccount(t *testing.T, pool *pgxpool.Pool, email string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1)
ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
RETURNING id`, email).Scan(&id); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	return id
}

func seedAuditEvents(t *testing.T, pool *pgxpool.Pool, spans []seedSpan) {
	t.Helper()
	ctx := context.Background()
	for _, span := range spans {
		// A row with no email names user 7, who has no account.
		userID := int64(7)
		if span.userEmail != "" {
			userID = seedAccount(t, pool, span.userEmail)
		}
		var parent, tool any
		if span.parentSpan != "" {
			parent = span.parentSpan
		}
		if span.toolName != "" {
			tool = span.toolName
		}
		_, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events
  (timestamp, user_id, user_email, project_id, event_type, action, http_method,
   status_code, duration_ms, is_error, tool_name, trace_id, span_id, parent_span_id)
VALUES ($1, $13, $2, $3, $4, $5, 'GET', $6, $7, $8, $9, $10, $11, $12)`,
			baseInstant.Add(span.offset), span.userEmail, span.projectID, span.eventType,
			span.action, span.statusCode, span.durationMS, span.isError, tool,
			span.traceID, span.spanID, parent, userID)
		if err != nil {
			t.Fatalf("seed audit event: %v", err)
		}
	}
}

/* ── span listing ──────────────────────────────────────────────────────── */

func TestAuditTrailListsSeededSpansWithTheirRealColumns(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "list_agents", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 42.5, traceID: "t-alpha", spanID: "s1"},
		{offset: time.Minute, eventType: "llm", action: "completion", userEmail: "bo@autotest.local",
			projectID: 2, statusCode: 500, durationMS: 1500, isError: true, traceID: "t-beta", spanID: "s2"},
	})

	listing := readSpans(t, router, "limit=50&offset=0")
	if listing.Total != 2 || len(listing.Rows) != 2 {
		t.Fatalf("listing = %d rows / total %d, want 2 / 2", len(listing.Rows), listing.Total)
	}

	// Default sort is timestamp DESC, so the later row leads.
	newest := listing.Rows[0]
	if newest.Action != "completion" || newest.EventType != "llm" {
		t.Fatalf("first row = %s/%s, want completion/llm", newest.Action, newest.EventType)
	}
	// The columns the page renders must arrive populated, not as nulls — every
	// one of them exists in centry.audit_events.
	if newest.StatusCode == nil || *newest.StatusCode != 500 {
		t.Fatalf("status_code = %v, want 500", newest.StatusCode)
	}
	if newest.DurationMS == nil || *newest.DurationMS != 1500 {
		t.Fatalf("duration_ms = %v, want 1500", newest.DurationMS)
	}
	if !newest.IsError {
		t.Fatalf("is_error = false, want true")
	}
	if newest.UserEmail == nil || *newest.UserEmail != "bo@autotest.local" {
		t.Fatalf("user_email = %v, want bo@autotest.local", newest.UserEmail)
	}
	if newest.TraceID == nil || *newest.TraceID != "t-beta" {
		t.Fatalf("trace_id = %v, want t-beta", newest.TraceID)
	}
	if newest.Timestamp == nil {
		t.Fatalf("timestamp is null")
	}
}

func TestAuditTrailPaginationIsStableAcrossTiedTimestamps(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	// Every row shares one timestamp. Without a tiebreaker, `ORDER BY timestamp
	// DESC LIMIT 1 OFFSET n` is free to return the same row twice across pages
	// and never return another — a real defect in the legacy original.
	spans := make([]seedSpan, 0, 6)
	for i := range 6 {
		spans = append(spans, seedSpan{
			eventType: "api", action: fmt.Sprintf("action_%d", i),
			userEmail: "ada@autotest.local", projectID: 1, statusCode: 200, durationMS: 5,
		})
	}
	seedAuditEvents(t, pool, spans)

	seen := map[int64]int{}
	for page := range 6 {
		listing := readSpans(t, router, fmt.Sprintf("limit=1&offset=%d", page))
		if len(listing.Rows) != 1 {
			t.Fatalf("page %d returned %d rows, want 1", page, len(listing.Rows))
		}
		seen[listing.Rows[0].ID]++
	}
	if len(seen) != 6 {
		t.Fatalf("paging through 6 tied rows one at a time yielded %d distinct rows, want 6", len(seen))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("row %d appeared on %d pages, want 1", id, count)
		}
	}
}

func TestAuditTrailFiltersAreAppliedByTheServer(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{eventType: "api", action: "list_agents", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 5, traceID: "t-a", spanID: "s1"},
		{offset: time.Minute, eventType: "tool", action: "invoke", userEmail: "bo@autotest.local",
			projectID: 2, statusCode: 500, durationMS: 900, isError: true, traceID: "t-b", spanID: "s2",
			toolName: "github_search"},
		{offset: 2 * time.Minute, eventType: "llm", action: "completion", userEmail: "cy@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 12000, traceID: "t-c", spanID: "s3"},
	})

	for _, testCase := range []struct {
		name    string
		query   string
		wantIDs []string // matched on `action`
	}{
		{"single event_type", "event_type=llm", []string{"completion"}},
		{"comma-separated event_type set", "event_type=api,tool", []string{"invoke", "list_agents"}},
		{"errors only", "is_error=true", []string{"invoke"}},
		{"project", "project_id=2", []string{"invoke"}},
		{"user", fmt.Sprintf("user_id=%d", seedAccount(t, pool, "bo@autotest.local")), []string{"invoke"}},
		// No writer fills tool_name, and the search box does not name it
		// (ADR-0058 E10.4a), so the search does not match it.
		{"search does not match the tool name", "search=github_sea", nil},
		{"search matches the user email", "search=cy@autotest", []string{"completion"}},
		{"duration lower bound", "duration_min=800", []string{"completion", "invoke"}},
		{"duration upper bound", "duration_max=800", []string{"list_agents"}},
		{"trace", "trace_id=t-c", []string{"completion"}},
		{"an unmatched filter returns nothing, not everything", "project_id=999", nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			listing := readSpans(t, router, "limit=50&"+testCase.query)
			got := make([]string, 0, len(listing.Rows))
			for _, row := range listing.Rows {
				got = append(got, row.Action)
			}
			if listing.Total != len(testCase.wantIDs) {
				t.Fatalf("total = %d, want %d (rows %v)", listing.Total, len(testCase.wantIDs), got)
			}
			if len(got) != len(testCase.wantIDs) {
				t.Fatalf("rows = %v, want %v", got, testCase.wantIDs)
			}
			for _, want := range testCase.wantIDs {
				if !containsString(got, want) {
					t.Fatalf("rows = %v, missing %q", got, want)
				}
			}
		})
	}
}

func TestAuditTrailDateRangeExcludesRowsOutsideIt(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: -2 * time.Hour, eventType: "api", action: "too_early", projectID: 1, durationMS: 5},
		{offset: 0, eventType: "api", action: "inside", projectID: 1, durationMS: 5},
		{offset: 2 * time.Hour, eventType: "api", action: "too_late", projectID: 1, durationMS: 5},
	})

	listing := readSpans(t, router, fmt.Sprintf("limit=50&date_from=%s&date_to=%s",
		baseInstant.Add(-time.Hour).Format(time.RFC3339),
		baseInstant.Add(time.Hour).Format(time.RFC3339)))

	if listing.Total != 1 || len(listing.Rows) != 1 || listing.Rows[0].Action != "inside" {
		t.Fatalf("date-bounded listing returned %d rows (total %d), want only \"inside\"",
			len(listing.Rows), listing.Total)
	}
}

func TestAuditTrailRejectsAnUnknownSortColumnInsteadOfInterpolatingIt(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	seedAuditEvents(t, pool, []seedSpan{
		{eventType: "api", action: "survivor", projectID: 1, durationMS: 5},
	})

	listing := readSpans(t, router, "limit=50&sort_by="+
		"timestamp%3B+DROP+TABLE+centry.audit_events")
	if listing.Total != 1 {
		t.Fatalf("total = %d after an injected sort_by, want 1", listing.Total)
	}

	// The table must still be there: an interpolated ORDER BY would have run
	// the statement, and a listing that merely errored would also "pass" a
	// status-only assertion.
	var remaining int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM centry.audit_events`).Scan(&remaining); err != nil {
		t.Fatalf("audit_events is gone after an injected sort_by: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("audit_events holds %d rows, want 1", remaining)
	}
}

/* ── trace listing ─────────────────────────────────────────────────────── */

func TestAuditTracesGroupSpansAndAggregateThem(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /chat", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 10, traceID: "t-one", spanID: "root"},
		{offset: time.Second, eventType: "llm", action: "completion", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 200, durationMS: 2000, traceID: "t-one", spanID: "child1",
			parentSpan: "root"},
		{offset: 3 * time.Second, eventType: "tool", action: "search", userEmail: "ada@autotest.local",
			projectID: 1, statusCode: 500, durationMS: 500, isError: true, traceID: "t-one",
			spanID: "child2", parentSpan: "root"},
		{offset: time.Minute, eventType: "api", action: "GET /agents", userEmail: "bo@autotest.local",
			projectID: 2, statusCode: 200, durationMS: 20, traceID: "t-two", spanID: "solo"},
	})

	listing := readTraces(t, router, "limit=50")
	if listing.Total != 2 || len(listing.Rows) != 2 {
		t.Fatalf("trace listing = %d rows / total %d, want 2 / 2 (4 spans, 2 traces)",
			len(listing.Rows), listing.Total)
	}

	trace := traceByID(t, listing, "t-one")
	if trace.SpanCount != 3 {
		t.Fatalf("span_count = %d, want 3", trace.SpanCount)
	}
	if trace.ErrorCount != 1 || !trace.HasError {
		t.Fatalf("error_count/has_error = %d/%v, want 1/true", trace.ErrorCount, trace.HasError)
	}
	// The root is the parentless span, and the row is labelled with ITS action —
	// not with whichever span happened to sort first.
	if trace.RootAction == nil || *trace.RootAction != "POST /chat" {
		t.Fatalf("root_action = %v, want POST /chat", trace.RootAction)
	}
	if trace.RootEventType == nil || *trace.RootEventType != "api" {
		t.Fatalf("root_event_type = %v, want api", trace.RootEventType)
	}
	// duration spans the whole trace: last span END (3s + 500ms) minus first
	// span START (0), in milliseconds.
	if trace.DurationMS == nil || *trace.DurationMS < 3499 || *trace.DurationMS > 3501 {
		t.Fatalf("duration_ms = %v, want ~3500", trace.DurationMS)
	}
	if len(trace.EventTypes) != 3 {
		t.Fatalf("event_types = %v, want three distinct types", trace.EventTypes)
	}
}

func TestAuditTracesDoNotMultiplyOnMultipleRootSpans(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	// THREE parentless spans in one trace. A plain LEFT JOIN to resolve the
	// root would emit this trace three times while `total` said one — the
	// row-multiplication defect the admin user listing shipped before A14.
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "first_root", projectID: 1, durationMS: 10, traceID: "t-multi", spanID: "r1"},
		{offset: time.Second, eventType: "rpc", action: "second_root", projectID: 1, durationMS: 10, traceID: "t-multi", spanID: "r2"},
		{offset: 2 * time.Second, eventType: "rpc", action: "third_root", projectID: 1, durationMS: 10, traceID: "t-multi", spanID: "r3"},
	})

	listing := readTraces(t, router, "limit=50")
	if listing.Total != 1 {
		t.Fatalf("total = %d, want 1", listing.Total)
	}
	if len(listing.Rows) != 1 {
		t.Fatalf("trace with 3 parentless spans occupied %d rows, want 1", len(listing.Rows))
	}
	if listing.Rows[0].SpanCount != 3 {
		t.Fatalf("span_count = %d, want 3", listing.Rows[0].SpanCount)
	}
	// Ties between parentless spans resolve by timestamp, deterministically.
	// The legacy runtime resolved them by dict overwrite — whichever row came back last.
	if listing.Rows[0].RootAction == nil || *listing.Rows[0].RootAction != "first_root" {
		t.Fatalf("root_action = %v, want first_root (the earliest parentless span)", listing.Rows[0].RootAction)
	}
}

func TestAuditTracesFallBackToTheEarliestSpanWhenNoneIsParentless(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: time.Second, eventType: "tool", action: "later_child", projectID: 1, durationMS: 10,
			traceID: "t-orphan", spanID: "c2", parentSpan: "missing"},
		{offset: 0, eventType: "llm", action: "earliest_child", projectID: 1, durationMS: 10,
			traceID: "t-orphan", spanID: "c1", parentSpan: "missing"},
	})

	listing := readTraces(t, router, "limit=50")
	if len(listing.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(listing.Rows))
	}
	if listing.Rows[0].RootAction == nil || *listing.Rows[0].RootAction != "earliest_child" {
		t.Fatalf("root_action = %v, want earliest_child", listing.Rows[0].RootAction)
	}
}

func TestAuditTracesDurationFilterAppliesToTheTraceNotTheSpan(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	// Every individual span is under 100ms, but the trace as a whole lasts 5s.
	// A duration filter applied to the SPANS would drop this trace from the
	// 1-10s band the heatmap drill-down asks for.
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "start", projectID: 1, durationMS: 20, traceID: "t-slow", spanID: "r"},
		{offset: 5 * time.Second, eventType: "tool", action: "finish", projectID: 1, durationMS: 20,
			traceID: "t-slow", spanID: "c", parentSpan: "r"},
	})

	listing := readTraces(t, router, "limit=50&duration_min=1000&duration_max=10000")
	if listing.Total != 1 || len(listing.Rows) != 1 {
		t.Fatalf("trace listing = %d rows / total %d for the 1-10s band, want 1 / 1",
			len(listing.Rows), listing.Total)
	}
	if listing.Rows[0].TraceID != "t-slow" {
		t.Fatalf("trace_id = %s, want t-slow", listing.Rows[0].TraceID)
	}
}

// ADR-0058 E10.1: a row stored with no trace id (before shared 0301 gave
// every row one) is a one-span trace
// keyed 'row-<id>' in the default Traces view and the trace heatmap, and the
// trace_id filter takes that key as well as a real trace id.
func TestAuditTracesShowARowStoredWithNoTraceAsATraceOfItsOwn(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	var untracedID int64
	// newAuditPool applies the bootstrap table only, without the trigger of
	// shared 0301, so this row is stored exactly as one written before it.
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error)
VALUES ($1, 'api', 'untraced', 5, false) RETURNING id`, baseInstant).Scan(&untracedID); err != nil {
		t.Fatalf("seed untraced span: %v", err)
	}
	seedAuditEvents(t, pool, []seedSpan{
		{offset: time.Second, eventType: "api", action: "traced", projectID: 1, durationMS: 5, traceID: "t-real", spanID: "s"},
		{offset: 2 * time.Second, eventType: "api", action: "traced child", projectID: 1, durationMS: 5,
			traceID: "t-real", spanID: "s2", parentSpan: "s"},
	})
	key := fmt.Sprintf("row-%d", untracedID)

	listing := readTraces(t, router, "limit=50")
	if listing.Total != 2 || len(listing.Rows) != 2 {
		t.Fatalf("traces = %d rows / total %d, want 2 / 2 (the untraced row is a trace of its own)",
			len(listing.Rows), listing.Total)
	}
	byKey := map[string]auditTraceRow{}
	for _, row := range listing.Rows {
		byKey[row.TraceID] = row
	}
	untraced, ok := byKey[key]
	if !ok || untraced.SpanCount != 1 || untraced.RootAction == nil || *untraced.RootAction != "untraced" {
		t.Fatalf("trace %s = %+v, want one span rooted at the untraced row", key, untraced)
	}
	if real := byKey["t-real"]; real.SpanCount != 2 || real.RootAction == nil || *real.RootAction != "traced" {
		t.Fatalf("trace t-real = %+v, want two spans rooted at traced", real)
	}

	// The trace_id filter: the row key, and a real trace id.
	if spans := readSpans(t, router, "limit=50&trace_id="+key); spans.Total != 1 || spans.Rows[0].ID != untracedID {
		t.Fatalf("spans of %s = %+v, want the one untraced row", key, spans)
	}
	if spans := readSpans(t, router, "limit=50&trace_id=t-real"); spans.Total != 2 {
		t.Fatalf("spans of t-real = %d, want 2", spans.Total)
	}
	if traces := readTraces(t, router, "limit=50&trace_id="+key); traces.Total != 1 || traces.Rows[0].TraceID != key {
		t.Fatalf("traces filtered to %s = %+v", key, traces)
	}
	if spans := readSpans(t, router, "limit=50&trace_id=row-999999"); spans.Total != 0 {
		t.Fatalf("an unknown row key matched %d spans", spans.Total)
	}

	from, to := baseInstant.Add(-5*time.Minute), baseInstant.Add(5*time.Minute)
	heatmap := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_trace_heatmap", from, to, "")), "GET audit_trace_heatmap")
	if heatmap.Metadata.TotalTraces != 2 {
		t.Fatalf("total_traces = %d, want 2 (the untraced row counted)", heatmap.Metadata.TotalTraces)
	}
}

// ADR-0058 E10.2: the default query of each tab (`tab=user|system`, no type
// chosen) returns the types the vocabulary files on it. The user tab is every
// type that is not a system type, so legal_hold, retention, session and chat
// rows show there, and so does a legacy type no writer emits any more (llm),
// which the type dropdown no longer offers.
func TestAuditTabsReturnTheirTypesAndTheUserTabKeepsUnknownTypes(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	types := []string{"api", "legal_hold", "retention", "session", "chat", "llm", "socketio", "schedule", "admin_task"}
	spans := make([]seedSpan, 0, len(types))
	for i, eventType := range types {
		spans = append(spans, seedSpan{offset: time.Duration(i) * time.Second, eventType: eventType,
			action: eventType + ".row", projectID: 1, durationMS: 5, traceID: "t-" + eventType, spanID: "s"})
	}
	seedAuditEvents(t, pool, spans)

	seen := func(listing auditSpanListing) map[string]bool {
		found := map[string]bool{}
		for _, row := range listing.Rows {
			found[row.EventType] = true
		}
		return found
	}
	user := seen(readSpans(t, router, "limit=50&tab=user"))
	for _, want := range []string{"api", "legal_hold", "retention", "session", "chat", "llm", "socketio"} {
		if !user[want] {
			t.Errorf("the user tab does not show the %s row", want)
		}
	}
	for _, unwanted := range []string{"schedule", "admin_task"} {
		if user[unwanted] {
			t.Errorf("the user tab shows the system %s row", unwanted)
		}
	}
	system := seen(readSpans(t, router, "limit=50&tab=system"))
	if len(system) != 2 || !system["schedule"] || !system["admin_task"] {
		t.Errorf("the system tab shows %v, want schedule and admin_task", system)
	}
	// The Traces view, the default, too.
	if traces := readTraces(t, router, "limit=50&tab=user"); traces.Total != 7 {
		t.Errorf("user tab traces = %d, want 7", traces.Total)
	}
	// A chosen type narrows within the tab.
	if listing := readSpans(t, router, "limit=50&tab=user&event_type=legal_hold"); listing.Total != 1 {
		t.Errorf("legal_hold on the user tab = %d rows, want 1", listing.Total)
	}
	if listing := readSpans(t, router, "limit=50&tab=system&event_type=legal_hold"); listing.Total != 0 {
		t.Errorf("legal_hold on the system tab = %d rows, want 0", listing.Total)
	}
}

// The event-type filter (ADR-0058 E10.8, issue 3646): event_type=retention on
// the trace read answers the retention rows and nothing else, a legacy type
// is still accepted, and a type the event-type read does not answer is
// refused 400 audit.event_type_unknown rather than read as an empty trail.
func TestAuditTraceReadFiltersByEventTypeAndRefusesAnUnknownOne(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "retention", action: "retention.policy.update", projectID: 1, durationMS: 4,
			traceID: "t-retention-1", spanID: "s1"},
		{offset: time.Second, eventType: "retention", action: "retention.override.set", projectID: 2, durationMS: 6,
			traceID: "t-retention-2", spanID: "s2"},
		{offset: 2 * time.Second, eventType: "api", action: "GET /api/v2/x", projectID: 1, durationMS: 3,
			traceID: "t-api", spanID: "s3"},
		{offset: 3 * time.Second, eventType: "legal_hold", action: "legal_hold.create", projectID: 1, durationMS: 9,
			traceID: "t-hold", spanID: "s4"},
		{offset: 4 * time.Second, eventType: "llm", action: "completion", projectID: 1, durationMS: 9,
			traceID: "t-llm", spanID: "s5"},
	})

	traces := readTraces(t, router, "limit=50&tab=user&event_type=retention")
	if traces.Total != 2 || len(traces.Rows) != 2 {
		t.Fatalf("event_type=retention traces = %d (%d rows), want 2", traces.Total, len(traces.Rows))
	}
	for _, row := range traces.Rows {
		if len(row.EventTypes) != 1 || row.EventTypes[0] != "retention" {
			t.Errorf("trace %s carries %v, want only retention", row.TraceID, row.EventTypes)
		}
	}
	// Without a tab, too, and repeated alongside another type.
	if got := readTraces(t, router, "limit=50&event_type=retention&event_type=legal_hold"); got.Total != 3 {
		t.Errorf("event_type=retention&event_type=legal_hold traces = %d, want 3", got.Total)
	}
	if got := readTraces(t, router, "limit=50&event_type=llm"); got.Total != 1 {
		t.Errorf("legacy event_type=llm traces = %d, want 1", got.Total)
	}

	for _, query := range []string{"event_type=retentions", "event_type=retention,unknown_type"} {
		recorder := auditGet(t, router, "/elitea_core/audit_traces/administration?"+withSeedWindow("limit=50&"+query))
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "audit.event_type_unknown") {
			t.Errorf("%s: status %d body %s, want 400 audit.event_type_unknown", query, recorder.Code, recorder.Body.String())
		}
	}
}

/* ── heatmaps ──────────────────────────────────────────────────────────── */

func heatmapURL(path string, from, to time.Time, extra string) string {
	target := fmt.Sprintf("/elitea_core/%s/administration?date_from=%s&date_to=%s",
		path, from.Format(time.RFC3339), to.Format(time.RFC3339))
	if extra != "" {
		target += "&" + extra
	}
	return target
}

func TestAuditHeatmapBucketsSpansByTimeAndDurationBand(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "fast", projectID: 1, durationMS: 5},
		{offset: 90 * time.Second, eventType: "api", action: "also_fast", projectID: 1, durationMS: 9},
		{offset: 20 * time.Minute, eventType: "llm", action: "slow", projectID: 1, durationMS: 20000},
	})

	// A 30-minute window ⇒ 1-minute buckets (the ≤1h row of the interval table).
	body := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_heatmap", baseInstant.Add(-5*time.Minute), baseInstant.Add(25*time.Minute), "")),
		"GET audit_heatmap")

	if body.Metadata.IntervalSeconds != 60 || body.Metadata.IntervalLabel != "1min" {
		t.Fatalf("interval = %ds/%q, want 60s/\"1min\"", body.Metadata.IntervalSeconds, body.Metadata.IntervalLabel)
	}
	if body.Metadata.TotalEvents != 3 {
		t.Fatalf("total_events = %d, want 3", body.Metadata.TotalEvents)
	}
	// Five bands, slowest first — the client's Y axis, and the labels it maps
	// back to millisecond bounds on a cell click.
	if len(body.Data) != 5 {
		t.Fatalf("series = %d, want 5 bands", len(body.Data))
	}
	if body.Data[0].ID != ">10s" || body.Data[4].ID != "<10ms" {
		t.Fatalf("band order = %s … %s, want >10s … <10ms", body.Data[0].ID, body.Data[4].ID)
	}
	// The two 5ms/9ms spans share the "<10ms" band but are 90 seconds apart, so
	// they must occupy two DIFFERENT time buckets on the 1-minute grid — a
	// bucket expression that ignored the timestamp would pile them into one.
	fastest := seriesByID(t, body, "<10ms")
	if got := nonNullTotal(fastest); got != 2 {
		t.Fatalf("<10ms band holds %d events, want 2", got)
	}
	if buckets := nonNullBuckets(fastest); buckets != 2 {
		t.Fatalf("<10ms band occupies %d buckets, want 2 (the spans are 90s apart on a 1min grid)", buckets)
	}
	if got := nonNullTotal(seriesByID(t, body, ">10s")); got != 1 {
		t.Fatalf(">10s band holds %d events, want 1", got)
	}
	// Bands with nothing in them are still present, all-null: a missing series
	// would collapse the Y axis.
	if got := nonNullBuckets(seriesByID(t, body, "1-10s")); got != 0 {
		t.Fatalf("1-10s band holds %d non-null buckets, want 0", got)
	}

	// Every requested minute is represented, including those with no events —
	// otherwise the time axis silently compresses over quiet periods.
	if body.Metadata.BucketCount != len(body.Data[0].Data) {
		t.Fatalf("bucket_count = %d but the series carries %d points",
			body.Metadata.BucketCount, len(body.Data[0].Data))
	}
	if body.Metadata.BucketCount != 31 {
		t.Fatalf("bucket_count = %d, want 31 (a 30-minute window on a 1-minute grid)", body.Metadata.BucketCount)
	}
}

func TestAuditHeatmapExcludesSpansWithNoRecordedDuration(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error)
VALUES ($1, 'api', 'no_duration', NULL, false)`, baseInstant); err != nil {
		t.Fatalf("seed duration-less span: %v", err)
	}

	body := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_heatmap", baseInstant.Add(-5*time.Minute), baseInstant.Add(5*time.Minute), "")),
		"GET audit_heatmap")

	// A NULL duration compares false against every bound, so an unguarded CASE
	// would drop it into the else branch and invent a ">10s" event.
	if body.Metadata.TotalEvents != 0 {
		t.Fatalf("total_events = %d, want 0", body.Metadata.TotalEvents)
	}
	if got := nonNullTotal(seriesByID(t, body, ">10s")); got != 0 {
		t.Fatalf(">10s band holds %d events, want 0", got)
	}
}

func TestAuditTraceHeatmapCountsTracesNotSpans(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	// ONE trace, FIVE spans. The two heatmaps must therefore disagree — which
	// is the whole point of having both, and what a stub returning `{}` hid.
	spans := make([]seedSpan, 0, 5)
	for i := range 5 {
		spans = append(spans, seedSpan{
			offset: time.Duration(i) * time.Second, eventType: "llm",
			action: fmt.Sprintf("span_%d", i), projectID: 1, durationMS: 30,
			traceID: "t-wide", spanID: fmt.Sprintf("s%d", i),
		})
	}
	seedAuditEvents(t, pool, spans)

	from, to := baseInstant.Add(-5*time.Minute), baseInstant.Add(5*time.Minute)

	traceBody := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_trace_heatmap", from, to, "")), "GET audit_trace_heatmap")
	if traceBody.Metadata.TotalTraces != 1 {
		t.Fatalf("total_traces = %d, want 1", traceBody.Metadata.TotalTraces)
	}
	// The trace lasts 4s + the last span's 30ms ⇒ the 1-10s band, even though
	// every individual span is 30ms (the 10-100ms band).
	if got := nonNullTotal(seriesByID(t, traceBody, "1-10s")); got != 1 {
		t.Fatalf("1-10s band holds %d traces, want 1", got)
	}
	if got := nonNullTotal(seriesByID(t, traceBody, "10-100ms")); got != 0 {
		t.Fatalf("10-100ms band holds %d traces, want 0 — that is the SPAN duration", got)
	}

	spanBody := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_heatmap", from, to, "")), "GET audit_heatmap")
	if spanBody.Metadata.TotalEvents != 5 {
		t.Fatalf("total_events = %d, want 5", spanBody.Metadata.TotalEvents)
	}
	if got := nonNullTotal(seriesByID(t, spanBody, "10-100ms")); got != 5 {
		t.Fatalf("span 10-100ms band holds %d events, want 5", got)
	}
}

func TestHeatmapIntervalWidensWithTheRequestedRange(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	for _, testCase := range []struct {
		window    time.Duration
		wantLabel string
	}{
		{30 * time.Minute, "1min"},
		{5 * time.Hour, "5min"},
		{20 * time.Hour, "15min"},
		{5 * 24 * time.Hour, "1h"},
		{20 * 24 * time.Hour, "4h"},
		{90 * 24 * time.Hour, "1d"},
	} {
		t.Run(testCase.wantLabel, func(t *testing.T) {
			body := decodeOK[heatmapBody](t,
				auditGet(t, router, heatmapURL("audit_heatmap", baseInstant, baseInstant.Add(testCase.window), "")),
				"GET audit_heatmap")
			if body.Metadata.IntervalLabel != testCase.wantLabel {
				t.Fatalf("a %s window bucketed at %q, want %q",
					testCase.window, body.Metadata.IntervalLabel, testCase.wantLabel)
			}
		})
	}
}

func TestHeatmapRejectsAnUnusableDateRange(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	for _, testCase := range []struct {
		name   string
		target string
	}{
		{"no bounds at all", "/elitea_core/audit_heatmap/administration"},
		{"only date_from", "/elitea_core/audit_heatmap/administration?date_from=" + baseInstant.Format(time.RFC3339)},
		{"inverted range", heatmapURL("audit_heatmap", baseInstant.Add(time.Hour), baseInstant, "")},
		{"a range too wide to chart", heatmapURL("audit_heatmap", baseInstant.AddDate(-200, 0, 0), baseInstant, "")},
		{"trace heatmap, same rule", "/elitea_core/audit_trace_heatmap/administration"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			// 400, not an empty 200: an unusable range is the caller's mistake,
			// and answering "no data" for it is indistinguishable from a quiet
			// period with the axis silently wrong.
			if recorder := auditGet(t, router, testCase.target); recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
		})
	}
}

func TestHeatmapHonoursTheSameFiltersAsTheListing(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))

	seedAuditEvents(t, pool, []seedSpan{
		{eventType: "api", action: "kept", projectID: 1, durationMS: 5, traceID: "t-a", spanID: "s1"},
		{offset: time.Minute, eventType: "llm", action: "filtered_out", projectID: 2, durationMS: 5,
			traceID: "t-b", spanID: "s2"},
	})

	from, to := baseInstant.Add(-5*time.Minute), baseInstant.Add(5*time.Minute)
	body := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_heatmap", from, to, "event_type=api&project_id=1")),
		"GET audit_heatmap")

	// The heatmap and the table must agree: a chart drawn over unfiltered data
	// while the table below it is filtered is a lie about the same query.
	if body.Metadata.TotalEvents != 1 {
		t.Fatalf("total_events = %d under event_type=api&project_id=1, want 1", body.Metadata.TotalEvents)
	}
}

/* ── helpers ───────────────────────────────────────────────────────────── */

func containsString(haystack []string, needle string) bool {
	for _, candidate := range haystack {
		if candidate == needle {
			return true
		}
	}
	return false
}

func traceByID(t *testing.T, listing auditTraceListing, traceID string) auditTraceRow {
	t.Helper()
	for _, row := range listing.Rows {
		if row.TraceID == traceID {
			return row
		}
	}
	t.Fatalf("trace %s missing from the listing", traceID)
	return auditTraceRow{}
}

func seriesByID(t *testing.T, body heatmapBody, id string) heatmapSeries {
	t.Helper()
	for _, series := range body.Data {
		if series.ID == id {
			return series
		}
	}
	t.Fatalf("band %q missing from the heatmap", id)
	return heatmapSeries{}
}

func nonNullTotal(series heatmapSeries) int64 {
	var total int64
	for _, point := range series.Data {
		if point.Y != nil {
			total += *point.Y
		}
	}
	return total
}

func nonNullBuckets(series heatmapSeries) int {
	count := 0
	for _, point := range series.Data {
		if point.Y != nil {
			count++
		}
	}
	return count
}

// newAuditPool creates an isolated database and applies the REAL bootstrap
// migration — the same 001_initial.sql a fresh deployment gets — so the
// centry.audit_events DDL this unit added to it is what the tests read through,
// rather than a second copy that could drift from it.
func newAuditPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf("elitea_audit_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		if _, dropErr := adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("drop database after pool open failure: %v", dropErr)
		}
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})

	initial, err := os.ReadFile(filepath.Join("..", "..", "..", "infra", "db", "migrations", "001_initial.sql"))
	if err != nil {
		t.Fatalf("read 001_initial.sql: %v", err)
	}
	if _, err := pool.Exec(ctx, string(initial)); err != nil {
		t.Fatalf("apply 001_initial.sql: %v", err)
	}
	// The readers take a row's actor label from actor_label (shared 0336,
	// ADR-0058 E11.1b); every migrated deployment has the column.
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS actor_label varchar(256)`); err != nil {
		t.Fatalf("add actor_label: %v", err)
	}
	// Shared 0399 adds what an agent's step carries (ADR-0064 F.3).
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events
    ADD COLUMN via varchar(16), ADD COLUMN mcp_client varchar(128), ADD COLUMN tool varchar(128),
    ADD COLUMN plan_id varchar(64), ADD COLUMN approval_id varchar(64), ADD COLUMN critical_apply varchar(16)`); err != nil {
		t.Fatalf("add the agent columns as shared 0399 does: %v", err)
	}
	// Shared 0336 also widens id and entity_id to bigint, and the id
	// sequence with them: 001_initial.sql still creates id SERIAL, but every
	// migrated deployment pages ids above 2^31 (E11.6b's keyset cursor).
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events ALTER COLUMN id TYPE bigint, ALTER COLUMN entity_id TYPE bigint;
ALTER SEQUENCE centry.audit_events_id_seq AS bigint`); err != nil {
		t.Fatalf("widen the audit ids as shared 0336 does: %v", err)
	}
	// The naive-clock probe the dbtest template installs, after the last
	// schema statement: a writer that stores the session-local clock in a
	// `timestamp` WITHOUT time zone column fails instead of passing unread.
	if err := dbtest.InstallNaiveClockProbe(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

/* ── default window (ADR-0058 E11.6a, issue 2486) ──────────────────────── */

type auditWindowBody struct {
	DateFrom *time.Time `json:"date_from"`
	DateTo   *time.Time `json:"date_to"`
	Total    int        `json:"total"`
	Rows     []struct {
		Action string `json:"action"`
	} `json:"rows"`
}

// A request without dates reads the last 30 days and says so; a request
// with dates gets them back unchanged.
func TestAuditReadsDefaultToThirtyDaysAndStateTheWindow(t *testing.T) {
	pool := newAuditPool(t)
	now := time.Now().UTC()
	for _, row := range []struct {
		action string
		at     time.Time
	}{{"recent", now.Add(-24 * time.Hour)}, {"old", now.Add(-40 * 24 * time.Hour)}} {
		if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events (timestamp, user_id, project_id, event_type, action, is_error)
VALUES ($1, 7, 8801, 'api', $2, false)`, row.at, row.action); err != nil {
			t.Fatal(err)
		}
	}
	router := auditRouter(eliteacore.NewHandler(pool))
	router.Get("/elitea_core/project_user_activity/{mode}", eliteacore.NewHandler(pool).ProjectUserActivity)

	for _, path := range []string{
		"/elitea_core/audit/administration?limit=50",
		"/elitea_core/audit_traces/administration?limit=50",
		"/elitea_core/project_user_activity/administration?project_id=8801",
	} {
		before := time.Now().UTC()
		body := decodeOK[auditWindowBody](t, auditGet(t, router, path), path)
		after := time.Now().UTC()
		if body.DateFrom == nil || body.DateTo == nil {
			t.Fatalf("%s: no window in the response", path)
		}
		if got := body.DateTo.Sub(*body.DateFrom); got != 30*24*time.Hour {
			t.Fatalf("%s: default window is %s, want 30 days", path, got)
		}
		nextMidnight := func(at time.Time) time.Time {
			y, m, d := at.Date()
			return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
		}
		if end := body.DateTo.UTC(); !end.Equal(nextMidnight(before)) && !end.Equal(nextMidnight(after)) {
			t.Fatalf("%s: default window ends at %s, not at the next UTC midnight after the read", path, body.DateTo)
		}
		if strings.HasPrefix(path, "/elitea_core/audit/") && (body.Total != 1 || body.Rows[0].Action != "recent") {
			t.Fatalf("%s: the default window returned %d rows, want only the recent one", path, body.Total)
		}
	}

	from, to := "2025-01-02T03:04:05Z", "2025-02-03T04:05:06Z"
	for _, path := range []string{
		"/elitea_core/audit/administration?limit=50&date_from=" + from + "&date_to=" + to,
		"/elitea_core/audit_traces/administration?limit=50&date_from=" + from + "&date_to=" + to,
		"/elitea_core/project_user_activity/administration?project_id=8801&date_from=" + from + "&date_to=" + to,
	} {
		body := decodeOK[auditWindowBody](t, auditGet(t, router, path), path)
		if body.DateFrom == nil || body.DateTo == nil ||
			body.DateFrom.UTC().Format(time.RFC3339) != from || body.DateTo.UTC().Format(time.RFC3339) != to {
			t.Fatalf("%s: window %v to %v, want the request's dates unchanged", path, body.DateFrom, body.DateTo)
		}
	}
	// One date given: the other side stays open.
	body := decodeOK[auditWindowBody](t, auditGet(t, router, "/elitea_core/audit/administration?date_from="+from), "one-sided")
	if body.DateTo != nil || body.Total != 2 {
		t.Fatalf("one-sided window: date_to %v, total %d; want an open end and both rows", body.DateTo, body.Total)
	}
}

/* ── index use on a trail of 200 000 rows (ADR-0058 E11.6a) ────────────── */

// queryRecorder keeps every statement that reads centry.audit_events.
type queryRecorder struct {
	mu      sync.Mutex
	queries []recordedQuery
}

type recordedQuery struct {
	sql  string
	args []any
}

func (r *queryRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "centry.audit_events") {
		r.mu.Lock()
		r.queries = append(r.queries, recordedQuery{sql: data.SQL, args: data.Args})
		r.mu.Unlock()
	}
	return ctx
}

func (r *queryRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *queryRecorder) take() []recordedQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.queries
	r.queries = nil
	return out
}

// planNodes flattens an EXPLAIN (FORMAT JSON) plan.
func planNodes(node map[string]any, into *[]map[string]any) {
	*into = append(*into, node)
	if children, ok := node["Plans"].([]any); ok {
		for _, child := range children {
			if m, ok := child.(map[string]any); ok {
				planNodes(m, into)
			}
		}
	}
}

// explainIndexes plans the recorded query and returns the indexes it reads
// on centry.audit_events, failing on a sequential scan of the table.
func explainIndexes(t *testing.T, pool *pgxpool.Pool, query recordedQuery) []string {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(), "EXPLAIN (FORMAT JSON) "+query.sql, query.args...).Scan(&raw); err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plans []map[string]any
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) == 0 {
		t.Fatalf("decode the plan: %v", err)
	}
	var nodes []map[string]any
	planNodes(plans[0]["Plan"].(map[string]any), &nodes)
	var indexes []string
	for _, node := range nodes {
		// A Bitmap Index Scan node names its index but no relation (the
		// Bitmap Heap Scan above it carries the relation), so indexes are
		// taken by name: every audit_events index is called ix_audit_events_*.
		if name, ok := node["Index Name"].(string); ok && strings.HasPrefix(name, "ix_audit_events_") {
			indexes = append(indexes, name)
		}
		if node["Relation Name"] == "audit_events" && node["Node Type"] == "Seq Scan" {
			t.Fatalf("a sequential scan of centry.audit_events in:\n%s\nplan: %s", query.sql, raw)
		}
	}
	return indexes
}

func TestTheActivityReadsUseTheCompositeIndexes(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	migration, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", "0345_audit_events_erasure_and_indexes.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 0345: %v", err)
	}
	// 200 000 rows over a year: 50 projects, 500 people.
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, user_id, project_id, event_type, action, is_error, duration_ms)
SELECT now() - (g % 365) * interval '1 day' - (g % 86400) * interval '1 second',
       1 + g % 500, 1 + g % 50, 'api', 'seeded', false, 3
  FROM generate_series(1, 200000) AS g`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE centry.audit_events`); err != nil {
		t.Fatal(err)
	}

	recorder := &queryRecorder{}
	config := pool.Config().Copy()
	config.ConnConfig.Tracer = recorder
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	router := auditRouter(eliteacore.NewHandler(traced))
	router.Get("/elitea_core/project_user_activity/{mode}", eliteacore.NewHandler(traced).ProjectUserActivity)

	for _, read := range []struct {
		path  string
		index string
	}{
		{"/elitea_core/project_user_activity/administration?project_id=7", "ix_audit_events_project_ts"},
		{"/elitea_core/audit/administration?limit=50&project_id=7", "ix_audit_events_project_ts"},
		{"/elitea_core/audit/administration?limit=50&user_id=42", "ix_audit_events_user_ts"},
	} {
		if recorder := auditGet(t, router, read.path); recorder.Code != http.StatusOK {
			t.Fatalf("%s: status %d", read.path, recorder.Code)
		}
		queries := recorder.take()
		if len(queries) == 0 {
			t.Fatalf("%s: no query of centry.audit_events was recorded", read.path)
		}
		for _, query := range queries {
			if indexes := explainIndexes(t, pool, query); !slices.Contains(indexes, read.index) {
				t.Fatalf("%s: the plan reads %v, want %s:\n%s", read.path, indexes, read.index, query.sql)
			}
		}
	}
}

/* ── a deleted person's email (ADR-0058 E11.1c, issue 2710) ────────────── */

// After a user is deleted, the Audit Trail, its traces, the per-user
// listing and the project activity name the person by id only: no read
// returns their email, also not from a row where they are the target.
func TestAuditReadsReturnNoEmailOfADeletedUser(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	migration, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", "0345_audit_events_erasure_and_indexes.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 0345: %v", err)
	}
	const email = "gone@autotest.local"
	gone := seedAccount(t, pool, email)
	keeper := seedAccount(t, pool, "keeper@autotest.local")
	now := time.Now().UTC()
	for i, row := range []struct {
		userID     int64
		userEmail  string
		entityType string
		entityID   any
		entityName string
	}{
		{gone, email, "", nil, ""},
		{gone, email, "project", int64(8801), "project 8801"},
		{keeper, "keeper@autotest.local", "user", gone, email},
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, user_id, user_email, project_id, event_type, action, is_error,
                                 entity_type, entity_id, entity_name, trace_id)
VALUES ($1, $2, $3, 8801, 'api', 'act', false, nullif($4, ''), $5, nullif($6, ''), $7)`,
			now.Add(-time.Duration(i)*time.Minute), row.userID, row.userEmail, row.entityType, row.entityID,
			row.entityName, fmt.Sprintf("%032d", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	router := auditRouter(eliteacore.NewHandler(pool))
	router.Get("/elitea_core/project_user_activity/{mode}", eliteacore.NewHandler(pool).ProjectUserActivity)
	paths := []string{
		"/elitea_core/audit/administration?limit=50",
		fmt.Sprintf("/elitea_core/audit/administration?limit=50&user_id=%d", gone),
		"/elitea_core/audit_traces/administration?limit=50",
		"/elitea_core/project_user_activity/administration?project_id=8801",
	}
	if body := auditGet(t, router, paths[0]).Body.String(); !strings.Contains(body, email) {
		t.Fatal("the fixture's target row does not show the email before the delete")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The account delete's order (issue 3579): the account row first, then
	// the erasure, which the database refuses for an account that exists.
	if _, err := tx.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.ErasePerson(ctx, tx, gone, email); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		recorder := auditGet(t, router, path)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, recorder.Code)
		}
		if strings.Contains(recorder.Body.String(), email) {
			t.Fatalf("%s still returns the deleted user's email", path)
		}
	}
}

/* ── keyset paging and the capped total (ADR-0058 E11.6b, issue 2714) ── */

// seedKeysetRows inserts n rows at baseInstant+offset(i), oldest first, and
// returns nothing: the walk reads them back.
func seedKeysetRows(t *testing.T, pool *pgxpool.Pool, prefix string, n int, offset func(int) time.Duration) {
	t.Helper()
	spans := make([]seedSpan, 0, n)
	for i := range n {
		spans = append(spans, seedSpan{
			offset: offset(i), eventType: "api", action: fmt.Sprintf("%s_%d", prefix, i),
			userEmail: "ada@autotest.local", projectID: 1, statusCode: 200, durationMS: 5,
		})
	}
	seedAuditEvents(t, pool, spans)
}

// Walk three pages newest first by cursor, inserting rows between the pages:
// newer rows (which sort before the cursor) and rows tied with the cursor's
// timestamp. No row of the original set repeats, none is skipped, and the
// rows inserted after the walk began never push an original row off a page.
func TestAuditTrailKeysetWalkNeitherRepeatsNorSkipsRowsInsertedBetweenPages(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	// Nine rows, three per timestamp: ties must be broken by id.
	seedKeysetRows(t, pool, "original", 9, func(i int) time.Duration { return time.Duration(i/3) * time.Minute })
	var originals []int64
	if err := pool.QueryRow(context.Background(),
		`SELECT array_agg(id ORDER BY timestamp DESC, id DESC) FROM centry.audit_events WHERE action LIKE 'original_%'`).Scan(&originals); err != nil {
		t.Fatal(err)
	}

	seen := map[int64]int{}
	var walked []int64
	cursor := ""
	pages := 0
	for {
		query := "limit=3&sort_by=timestamp&sort_order=desc"
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		listing := readSpans(t, router, query)
		pages++
		for _, row := range listing.Rows {
			seen[row.ID]++
			if strings.HasPrefix(row.Action, "original_") {
				walked = append(walked, row.ID)
			}
		}
		if listing.NextCursor == nil {
			break
		}
		if pages > 10 {
			t.Fatal("the walk did not end")
		}
		cursor = *listing.NextCursor
		if pages <= 3 {
			// Rows written while the operator reads the first three pages:
			// one newer than everything (before the cursor: never read by
			// this walk) and one tied with the oldest original timestamp
			// (after the cursor: read once, in its place).
			seedKeysetRows(t, pool, fmt.Sprintf("inserted%d", pages), 2, func(i int) time.Duration {
				if i == 0 {
					return time.Hour
				}
				return 0
			})
		}
	}
	if pages < 3 {
		t.Fatalf("the walk read %d pages, want at least three", pages)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("row %d appeared on %d pages, want 1", id, n)
		}
	}
	if !slices.Equal(walked, originals) {
		t.Fatalf("the walk read the original rows %v, want each once in order %v", walked, originals)
	}
}

// A cursor carries a 64-bit id: a row id above 2^31 round-trips through
// next_cursor and the next page starts right after it.
func TestAuditTrailCursorCarriesAnIDAbove2To31(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	if _, err := pool.Exec(context.Background(),
		`SELECT setval(pg_get_serial_sequence('centry.audit_events', 'id'), 3000000000)`); err != nil {
		t.Fatalf("move the id sequence past 2^31: %v", err)
	}
	seedKeysetRows(t, pool, "big", 3, func(int) time.Duration { return 0 })
	first := readSpans(t, router, "limit=2")
	if len(first.Rows) != 2 || first.NextCursor == nil {
		t.Fatalf("first page: %d rows, next_cursor %v", len(first.Rows), first.NextCursor)
	}
	if first.Rows[1].ID <= 1<<31 {
		t.Fatalf("row id %d is not above 2^31", first.Rows[1].ID)
	}
	second := readSpans(t, router, "limit=2&cursor="+url.QueryEscape(*first.NextCursor))
	if len(second.Rows) != 1 || second.Rows[0].ID >= first.Rows[1].ID || second.Rows[0].ID <= 1<<31 {
		t.Fatalf("second page: %+v after id %d", second.Rows, first.Rows[1].ID)
	}
	if second.NextCursor != nil {
		t.Fatalf("the last page carries a next_cursor")
	}
}

// The total counts at most 10 000 rows: more matching rows answer 10000 and
// total_capped; include_total=false leaves both out.
func TestAuditTrailTotalIsCapped(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events (timestamp, user_id, event_type, action, http_method, status_code, duration_ms, is_error)
SELECT $1::timestamptz + n * interval '1 millisecond', 7, 'api', 'capped_' || n, 'GET', 200, 1, false
  FROM generate_series(1, 10005) AS n`, baseInstant); err != nil {
		t.Fatal(err)
	}
	listing := readSpans(t, router, "limit=5")
	if listing.Total != 10000 || !listing.TotalCapped {
		t.Fatalf("total = %d capped=%v, want 10000 capped", listing.Total, listing.TotalCapped)
	}
	narrow := readSpans(t, router, "limit=5&search=capped_1000")
	if narrow.TotalCapped || narrow.Total < 1 {
		t.Fatalf("a narrow filter: total %d capped=%v, want an exact count", narrow.Total, narrow.TotalCapped)
	}
	recorder := auditGet(t, router, "/elitea_core/audit/administration?limit=5&include_total=false&"+withSeedWindow(""))
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("include_total=false: %d %v", recorder.Code, err)
	}
	if _, ok := body["total"]; ok {
		t.Fatal("include_total=false still counted")
	}
	if _, ok := body["total_capped"]; ok {
		t.Fatal("include_total=false still sent total_capped")
	}
}

// A cursor is refused with another sort column, the other direction, or a
// value the list did not give out; offset paging of another sort carries no
// cursor.
func TestAuditTrailRefusesACursorItCannotPage(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	seedKeysetRows(t, pool, "refuse", 4, func(i int) time.Duration { return time.Duration(i) * time.Second })
	first := readSpans(t, router, "limit=2")
	if first.NextCursor == nil {
		t.Fatal("no cursor on a full time-sorted page")
	}
	cursor := url.QueryEscape(*first.NextCursor)
	for name, query := range map[string]string{
		"another column":  "limit=2&sort_by=action&cursor=" + cursor,
		"other direction": "limit=2&sort_order=asc&cursor=" + cursor,
		"not a cursor":    "limit=2&cursor=bm90LWEtY3Vyc29y",
		"not base64":      "limit=2&cursor=%25%25%25",
	} {
		recorder := auditGet(t, router, "/elitea_core/audit/administration?"+withSeedWindow(query))
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "audit.cursor_invalid") {
			t.Errorf("%s: status %d body %s, want 400 audit.cursor_invalid", name, recorder.Code, recorder.Body.String())
		}
	}
	byAction := readSpans(t, router, "limit=2&sort_by=action")
	if byAction.NextCursor != nil {
		t.Fatal("a sort by another column carries a cursor")
	}
}

// A page that ends exactly on the last row has no next_cursor: the read asks
// for one row more than the page, so the client offers no empty page.
func TestAuditTrailLastFullPageHasNoNextCursor(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	seedKeysetRows(t, pool, "exact", 4, func(i int) time.Duration { return time.Duration(i) * time.Second })
	first := readSpans(t, router, "limit=2")
	if len(first.Rows) != 2 || first.NextCursor == nil {
		t.Fatalf("first page: %d rows, next_cursor %v", len(first.Rows), first.NextCursor)
	}
	last := readSpans(t, router, "limit=2&cursor="+url.QueryEscape(*first.NextCursor))
	if len(last.Rows) != 2 || last.NextCursor != nil {
		t.Fatalf("last page: %d rows, next_cursor %v, want 2 rows and none", len(last.Rows), last.NextCursor)
	}
}
