package eliteacore

// The Audit Trail export (ADR-0058 decision 9, story E5.17, issue #2419):
//
//	GET /elitea_core/audit_export/administration?format=csv|json&<filters>
//
// It hands over exactly the rows the Audit Trail's span listing shows for the
// same filters (audit_query.go: the same parsed auditFilters, the same bound
// parameters, the same allow-listed sort), with the email resolved at read
// time as the listing resolves it (audit_identity.go). `view=traces` applies
// duration_min and duration_max to the whole trace, as the trace listing
// does, and exports the spans of the traces that match.
//
// # Bounded
//
// At most auditExportDefaultCap rows. The export first fixes the highest row
// id it will read; the count and the rows are both drawn below that id, so
// the headers and the file agree and rows written while it streams (its own
// audit row among them) stay out. The rows are streamed from the database to
// the client one at a time, never held in memory, and each window of rows
// must reach the client within auditExportWriteWindow. A cut file says so in
// X-Audit-Export-Truncated and X-Audit-Export-Total.
//
// The connection is held only while a statement runs: the audit row is
// written between the count and the stream, never while a read holds one.
//
// # Never silently short
//
// Once the status is sent, a failed read or write, or fewer rows than
// X-Audit-Export-Rows announced, aborts the response (http.ErrAbortHandler):
// the client sees a failed download, never a short file that looks whole.
//
// # Audited before the first byte
//
// One centry.audit_events row (action `audit.export`, entity type
// `audit_trail`) is written and committed BEFORE the status is sent: the
// format, the row count, whether it was cut, and the filter summary. Never a
// row's content, and never the text of a free-text filter (the search box,
// the entity and action filters), which could hold a person's address: those
// are named, not quoted. When the row cannot be written the route answers 503
// and sends nothing, as the entitlement export does
// (internal/api/v2/entitlements/handler.go).
//
// The route sits under /elitea_core/, not /admin/, so the audit middleware
// does not write this row for it; a GET is not audited by default.

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// auditExportDefaultCap bounds one export.
	auditExportDefaultCap = 100_000

	// AuditExportRowsHeader is the number of rows the file holds.
	AuditExportRowsHeader = "X-Audit-Export-Rows"
	// AuditExportTotalHeader is the number of rows the filters match.
	AuditExportTotalHeader = "X-Audit-Export-Total"
	// AuditExportTruncatedHeader is "true" when the file was cut at the cap.
	AuditExportTruncatedHeader = "X-Audit-Export-Truncated"

	// AuditExportAction is the action of the export's own audit row.
	AuditExportAction = "audit.export"
	// auditExportEntityType is its entity type.
	auditExportEntityType = "audit_trail"

	maxAuditExportSummary = 256
	// maxAuditExportFilterValue bounds one filter's value in the summary, so
	// a long list cannot push the others past maxAuditExportSummary.
	maxAuditExportFilterValue = 64

	// auditExportWriteWindow is how long one window of rows may take to
	// reach the client before the connection is dropped.
	auditExportWriteWindow = time.Minute
	// auditExportFlushRows is the window: the CSV flushes, and the write
	// deadline moves, every this many rows.
	auditExportFlushRows = 500
)

// errAuditExportNotRecorded refuses an export whose audit row was not written.
var errAuditExportNotRecorded = errors.New("audit export: the export could not be recorded")

// auditExportColumns is the CSV header, the auditSpan fields in order.
var auditExportColumns = []string{
	"id", "timestamp", "user_id", "user_email", "project_id", "event_type", "action",
	"http_method", "http_route", "status_code", "duration_ms", "is_error", "entity_name",
	"tool_name", "model_name", "trace_id", "span_id", "parent_span_id",
	"via", "mcp_client", "tool", "plan_id", "approval_id", "critical_apply",
}

// auditExportRequest is one parsed export.
type auditExportRequest struct {
	filters   auditFilters
	traceView bool
	sortBy    string
	sortOrder string
	limit     int
	// bound is the highest row id the export reads (set by the read).
	bound int64
}

// auditExportRecord is the export's own audit row.
type auditExportRecord struct {
	UserID    int64
	Actor     string
	Route     string
	Format    string
	Rows      int64
	Total     int64
	Truncated bool
	Filters   string
}

// AuditExport serves `GET /elitea_core/audit_export/administration`.
func (h *Handler) AuditExport(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	format := query.Get("format")
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "json" {
		apierr.WriteStatus(w, http.StatusBadRequest, "format is csv or json")
		return
	}
	view := query.Get("view")
	if view != "" && view != "spans" && view != "traces" {
		apierr.WriteStatus(w, http.StatusBadRequest, "view is spans or traces")
		return
	}
	filters, ok := parseAuditRequest(w, r)
	if !ok {
		return
	}
	read, record := h.auditExportRead, h.auditExportRecord
	if read == nil {
		if h.pool == nil {
			apierr.WriteStatus(w, http.StatusServiceUnavailable, "the audit trail store is not configured")
			return
		}
		read = h.readAuditExport
	}
	if record == nil {
		record = h.recordAuditExport
	}
	principal, _ := auth.UserFromContext(r.Context())
	userID, _ := principal.OwningUserID()

	request := auditExportRequest{
		filters:   filters,
		traceView: view == "traces",
		sortBy:    query.Get("sort_by"),
		sortOrder: query.Get("sort_order"),
		limit:     h.auditExportLimit(),
	}
	route := ""
	if routeContext := chi.RouteContext(r.Context()); routeContext != nil {
		route = routeContext.RoutePattern()
	}

	controller := http.NewResponseController(w)
	extendDeadline := func() {
		if err := controller.SetWriteDeadline(time.Now().Add(auditExportWriteWindow)); err != nil &&
			!errors.Is(err, http.ErrNotSupported) {
			slog.WarnContext(r.Context(), "audit export: write deadline", "error", err)
		}
	}

	var (
		out     auditExportWriter
		sent    bool
		promise int64
		emitted int64
	)
	err := read(r.Context(), request, func(total int64) error {
		rows := min(total, int64(request.limit))
		truncated := total > rows
		if err := record(r.Context(), auditExportRecord{
			UserID: userID, Actor: principal.Email, Route: route, Format: format,
			Rows: rows, Total: total, Truncated: truncated,
			Filters: auditFilterSummary(request),
		}); err != nil {
			slog.ErrorContext(r.Context(), "audit export: not audited, refusing it", "format", format, "error", err)
			return errAuditExportNotRecorded
		}
		header := w.Header()
		header.Set("Cache-Control", "no-store")
		header.Set(AuditExportRowsHeader, strconv.FormatInt(rows, 10))
		header.Set(AuditExportTotalHeader, strconv.FormatInt(total, 10))
		header.Set(AuditExportTruncatedHeader, strconv.FormatBool(truncated))
		filename := "audit-trail-" + time.Now().UTC().Format("20060102T150405Z") + "." + format
		header.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		if format == "csv" {
			header.Set("Content-Type", "text/csv; charset=utf-8")
		} else {
			header.Set("Content-Type", "application/json")
		}
		extendDeadline()
		w.WriteHeader(http.StatusOK)
		sent, promise = true, rows
		var err error
		out, err = newAuditExportWriter(w, format)
		return err
	}, func(span auditSpan) error {
		emitted++
		if emitted%auditExportFlushRows == 0 {
			extendDeadline()
		}
		return out.write(span)
	})
	switch {
	case !sent && errors.Is(err, errAuditExportNotRecorded):
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the export could not be recorded in the audit trail")
		return
	case !sent && err != nil:
		slog.ErrorContext(r.Context(), "audit export: read", "error", err)
		auditReadFailed(w, "audit trail export")
		return
	case !sent:
		// read returned without calling before: nothing was counted.
		slog.ErrorContext(r.Context(), "audit export: the read sent nothing")
		auditReadFailed(w, "audit trail export")
		return
	}
	if err == nil && emitted != promise {
		err = fmt.Errorf("audit export: %d rows sent of the %d announced", emitted, promise)
	}
	if err == nil {
		err = out.close()
	}
	if err != nil {
		// The status is sent: abort the response so the client sees a failed
		// download rather than a short file that looks complete.
		slog.ErrorContext(r.Context(), "audit export: cut short, aborting", "error", err)
		panic(http.ErrAbortHandler)
	}
}

func (h *Handler) auditExportLimit() int {
	if h.auditExportCap > 0 {
		return h.auditExportCap
	}
	return auditExportDefaultCap
}

/* ── the read ──────────────────────────────────────────────────────────── */

// readAuditExport fixes the highest row id it will read, counts the matching
// rows below it, calls before with the count (which writes the audit row: no
// connection is held then), then streams at most request.limit rows below the
// same id to emit. Each statement holds a pooled connection only while it
// runs; the stream is one statement, so it reads one consistent snapshot.
func (h *Handler) readAuditExport(
	ctx context.Context, request auditExportRequest,
	before func(total int64) error, emit func(auditSpan) error,
) error {
	identity, err := h.resolveAuditIdentity(ctx)
	if err != nil {
		return err
	}
	var bound int64
	if err := h.pool.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM centry.audit_events`).Scan(&bound); err != nil {
		return fmt.Errorf("audit export: bound: %w", err)
	}
	request.bound = bound

	countArgs := &argList{}
	source, where := auditExportScope(request, identity, countArgs)
	var total int64
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s`, source, where),
		countArgs.values...).Scan(&total); err != nil {
		return fmt.Errorf("audit export: count: %w", err)
	}
	if err := before(total); err != nil {
		return err
	}
	args := &argList{}
	source, where = auditExportScope(request, identity, args)
	order := orderBy(request.sortBy, request.sortOrder, spanSortColumns(identity.email), "timestamp", "e.id")
	listSQL := fmt.Sprintf(`
SELECT e.id, e.timestamp, e.user_id, %s AS user_email, e.project_guid, e.event_type, e.action,
       e.http_method, e.http_route, e.status_code, e.duration_ms, e.is_error, e.entity_name,
       e.entity_type, COALESCE(e.entity_guid::text, e.entity_id::text),
       e.tool_name, e.model_name, e.trace_id, e.span_id, e.parent_span_id,
       e.via, e.mcp_client, e.tool, e.plan_id, e.approval_id, e.critical_apply
FROM %s
WHERE %s
ORDER BY %s
LIMIT %s`, identity.email, source, where, order, args.add(min(total, int64(request.limit))))
	rows, err := h.pool.Query(ctx, listSQL, args.values...)
	if err != nil {
		return fmt.Errorf("audit export: list: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		span, err := scanAuditSpan(rows)
		if err != nil {
			return err
		}
		if err := emit(span); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("audit export: rows: %w", err)
	}
	return nil
}

// auditExportScope is the FROM and WHERE of the export, below request.bound.
// The account table is always joined: every row needs its email. In the trace view the duration
// filters apply to the trace (its wall-clock span over the filtered rows, as
// traceAggregateSQL computes it), and the export holds the spans of the
// traces that match.
func auditExportScope(request auditExportRequest, identity auditIdentity, args *argList) (source, where string) {
	source = identity.source(true)
	filters := request.filters
	bounded := func(conditions []string) string {
		return whereClause(append(conditions, "e.id <= "+args.add(request.bound)))
	}
	if !request.traceView || (filters.durationMin == nil && filters.durationMax == nil) {
		return source, bounded(filters.conditions("e", identity.email, args, !request.traceView))
	}
	base := bounded(filters.conditions("e", identity.email, args, false))
	traces := fmt.Sprintf(`%s IN (
    SELECT a.trace_id FROM (
        SELECT %s AS trace_id,
               (MAX(EXTRACT(EPOCH FROM e.timestamp) + COALESCE(e.duration_ms, 0) / 1000)
                - MIN(EXTRACT(EPOCH FROM e.timestamp))) * 1000 AS duration_ms
        FROM %s
        WHERE %s
        GROUP BY 1
    ) AS a
    WHERE %s)`, traceKeySQL, traceKeySQL, source, base, whereClause(traceDurationConditions(filters, args)))
	return source, base + " AND " + traces
}

// scanAuditSpan scans one row of the span columns, in auditSpan order.
func scanAuditSpan(rows pgx.Rows) (auditSpan, error) {
	var span auditSpan
	if err := rows.Scan(
		&span.ID, &span.Timestamp, &span.UserID, &span.UserEmail, &span.ProjectID,
		&span.EventType, &span.Action, &span.HTTPMethod, &span.HTTPRoute, &span.StatusCode,
		&span.DurationMS, &span.IsError, &span.EntityName, &span.EntityType, &span.EntityID, &span.ToolName, &span.ModelName,
		&span.TraceID, &span.SpanID, &span.ParentSpanID,
		&span.Via, &span.MCPClient, &span.Tool, &span.PlanID, &span.ApprovalID, &span.CriticalApply,
	); err != nil {
		return auditSpan{}, fmt.Errorf("scan audit span: %w", err)
	}
	return span, nil
}

/* ── the audit row ─────────────────────────────────────────────────────── */

// recordAuditExport writes and commits the export's audit row. A reviewed raw
// insert (internal/audit trace_identity_guard_test.go): the batched recorder
// never fails, and this row must be able to refuse the export. The trace
// identity comes from the BEFORE INSERT trigger of shared 0301 and the chain
// link from the trigger of shared 0206.
func (h *Handler) recordAuditExport(ctx context.Context, record auditExportRecord) error {
	if h.pool == nil {
		return errors.New("audit export: no database")
	}
	var user any
	if record.UserID > 0 && record.UserID <= 1<<31-1 {
		user = int32(record.UserID)
	}
	// The person is the user id; no email is stored (ADR-0058 E11.1b). A
	// caller with no user id is named by its label.
	var actor any
	if label := audit.NonPersonLabel(record.Actor); label != "" && user == nil {
		actor = truncateRunes(label, 256)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, event_type, action, http_method, http_route, status_code, duration_ms, is_error, entity_type, entity_name)
VALUES (clock_timestamp(), $1, $2, 'api', $3, 'GET', $4, 200, 0, false, $5, $6)`,
		user, actor, AuditExportAction, truncateRunes(record.Route, 512), auditExportEntityType,
		truncateRunes(auditExportEntityName(record), maxAuditExportSummary)); err != nil {
		return fmt.Errorf("audit export: record: %w", err)
	}
	return nil
}

// auditExportEntityName is what the trail shows for the export: the format,
// the row count, the cut, and the filters.
func auditExportEntityName(record auditExportRecord) string {
	name := fmt.Sprintf("%s, %d rows", record.Format, record.Rows)
	if record.Truncated {
		name += fmt.Sprintf(" (cut from %d)", record.Total)
	}
	if record.Filters != "" {
		name += "; " + record.Filters
	}
	return name
}

// auditFilterSummary names every filter the export applied, the date window
// first, each value cut to maxAuditExportFilterValue so no filter can push the
// others past the summary's bound. A filter whose value is free text the
// caller typed (search, entity_name, action) is named without its value: the
// text can hold a person's address, and the audit row must not add personal
// data the export itself does not carry.
func auditFilterSummary(request auditExportRequest) string {
	f := request.filters
	var parts []string
	add := func(name, value string) {
		if utf8.RuneCountInString(value) > maxAuditExportFilterValue {
			value = truncateRunes(value, maxAuditExportFilterValue-1) + "…"
		}
		parts = append(parts, name+"="+value)
	}
	if f.dateFrom != nil {
		add("date_from", f.dateFrom.UTC().Format(time.RFC3339))
	}
	if f.dateTo != nil {
		add("date_to", f.dateTo.UTC().Format(time.RFC3339))
	}
	if request.traceView {
		add("view", "traces")
	}
	if f.tab != "" {
		add("tab", string(f.tab))
	}
	if f.httpMethod != "" {
		add("http_method", f.httpMethod)
	}
	if f.onlyErrors {
		add("is_error", "true")
	}
	if f.via != "" {
		add("via", f.via)
	}
	if f.userID != nil {
		add("user_id", strconv.FormatInt(*f.userID, 10))
	}
	if f.projectID != nil {
		add("project_id", f.projectID.String())
	}
	if f.durationMin != nil {
		add("duration_min", strconv.FormatFloat(*f.durationMin, 'f', -1, 64))
	}
	if f.durationMax != nil {
		add("duration_max", strconv.FormatFloat(*f.durationMax, 'f', -1, 64))
	}
	if f.traceID != "" {
		add("trace_id", f.traceID)
	}
	if len(f.eventTypes) > 0 {
		add("event_type", strings.Join(f.eventTypes, ","))
	}
	for _, text := range []struct {
		name string
		set  bool
	}{{"search", f.search != ""}, {"entity_name", f.entityName != ""}, {"action", f.action != ""}} {
		if text.set {
			parts = append(parts, text.name)
		}
	}
	if len(parts) == 0 {
		return "no filter"
	}
	return "filters: " + strings.Join(parts, " ")
}

func truncateRunes(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit])
}

/* ── the body ──────────────────────────────────────────────────────────── */

type auditExportWriter interface {
	write(auditSpan) error
	close() error
}

func newAuditExportWriter(w http.ResponseWriter, format string) (auditExportWriter, error) {
	if format == "json" {
		if _, err := w.Write([]byte("[")); err != nil {
			return nil, err
		}
		return &auditJSONWriter{w: w}, nil
	}
	out := csv.NewWriter(w)
	if err := out.Write(auditExportColumns); err != nil {
		return nil, err
	}
	return &auditCSVWriter{out: out}, nil
}

type auditJSONWriter struct {
	w    http.ResponseWriter
	rows int
}

func (j *auditJSONWriter) write(span auditSpan) error {
	body, err := json.Marshal(span)
	if err != nil {
		return err
	}
	if j.rows > 0 {
		body = append([]byte(","), body...)
	}
	j.rows++
	_, err = j.w.Write(body)
	return err
}

func (j *auditJSONWriter) close() error {
	_, err := j.w.Write([]byte("]\n"))
	return err
}

type auditCSVWriter struct {
	out  *csv.Writer
	rows int
}

func (c *auditCSVWriter) write(span auditSpan) error {
	c.rows++
	if err := c.out.Write(auditCSVRecord(span)); err != nil {
		return err
	}
	// Flush every window of rows so a long export streams.
	if c.rows%auditExportFlushRows == 0 {
		c.out.Flush()
		return c.out.Error()
	}
	return nil
}

func (c *auditCSVWriter) close() error {
	c.out.Flush()
	return c.out.Error()
}

// auditCSVRecord is one CSV line. Every text cell is neutralised
// (csvNeutral); numbers and booleans are written as they are.
func auditCSVRecord(span auditSpan) []string {
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return csvNeutral(*value)
	}
	integer := func(value *int64) string {
		if value == nil {
			return ""
		}
		return strconv.FormatInt(*value, 10)
	}
	timestamp := ""
	if span.Timestamp != nil {
		timestamp = span.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	status := ""
	if span.StatusCode != nil {
		status = strconv.FormatInt(int64(*span.StatusCode), 10)
	}
	duration := ""
	if span.DurationMS != nil {
		duration = strconv.FormatFloat(*span.DurationMS, 'f', -1, 64)
	}
	return []string{
		strconv.FormatInt(span.ID, 10), timestamp, integer(span.UserID), text(span.UserEmail),
		projectText(span.ProjectID), csvNeutral(span.EventType), csvNeutral(span.Action),
		text(span.HTTPMethod), text(span.HTTPRoute), status, duration, strconv.FormatBool(span.IsError),
		text(span.EntityName), text(span.ToolName), text(span.ModelName), text(span.TraceID),
		text(span.SpanID), text(span.ParentSpanID),
		text(span.Via), text(span.MCPClient), text(span.Tool), text(span.PlanID), text(span.ApprovalID), text(span.CriticalApply),
	}
}

// csvNeutral defuses a text cell a spreadsheet would run as a formula: one
// that starts with `=`, `+`, `-`, `@`, a tab or a carriage return gets a
// leading `'`, as the access review export does.
func csvNeutral(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}

// projectText is the GUID of the project of a span as the export prints it:
// empty for a row that has no project, or that was written before the switch.
func projectText(id *objectids.ProjectID) string {
	if id == nil {
		return ""
	}
	return id.String()
}
