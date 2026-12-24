package eliteacore

// Query construction for the four admin audit-trail reads (unit A14, #200).
//
// The wire contract is not invented: it mirrors the legacy handlers the
// existing admin_ui client already speaks to —
//   legacy/plugins/elitea_core/api/v2/audit.py
//   legacy/plugins/elitea_core/api/v2/audit_traces.py
//   legacy/plugins/elitea_core/api/v2/audit_heatmap.py
//   legacy/plugins/elitea_core/api/v2/audit_trace_heatmap.py
// — same paths, same query parameters, same body keys.
//
// The rows come from `centry.audit_events`. Nothing in THIS file writes: the
// audit surface is read-only, by design. The producer is internal/audit, driven
// by the middleware in internal/api/middleware/audit.go, and it emits the same
// `event_type`/`action` vocabulary these queries filter and group by — the
// legacy tracing plugin's (legacy/plugins/tracing/utils/audit_processor.py).
//
// ## Every filter is a bound parameter, and every identifier is allow-listed
//
// `sort_by` / `sort_order` reach an ORDER BY, and the heatmap's bucket width
// reaches an arithmetic expression, so neither can be taken from the request
// verbatim. Both are looked up in a fixed map/table and an unknown value falls
// back to the default — the same shape as `sortableUserColumns` in
// internal/api/v2/admin/users.go. Everything else is a `$n` placeholder.

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// auditTable is the one table this file reads. Qualified with the shared
// `centry` schema, like every other central table in this service
// (centry.project, centry.secrets_key, centry.notifications, …).
const auditTable = `centry.audit_events`

// auditViaAnyAgent is the `via` filter for every row an agent made, whatever
// way it came in.
const auditViaAnyAgent = "any_agent"

// auditFilters is the parsed query string, shared by all four endpoints
// because the legacy runtime accepts the same filter set on all four.
type auditFilters struct {
	search     string
	tab        audit.AuditTab
	eventTypes []string
	httpMethod string
	onlyErrors bool
	via        string
	userID     *int64
	projectID  *int64
	// projectGUID is the project_id of the query when it is a GUID (ADR-0068).
	// It selects the rows written after the switch, which carry project_guid;
	// the rows before it name their project by a number and are in the
	// platform-wide export. The number form above is deleted with the numbers
	// in the story that types the ids (#4475), and this becomes the only filter.
	projectGUID *uuid.UUID
	traceID     string
	entityName  string
	action      string
	dateFrom    *time.Time
	dateTo      *time.Time
	durationMin *float64
	durationMax *float64
}

func parseAuditFilters(r *http.Request) auditFilters {
	query := r.URL.Query()
	return auditFilters{
		search:      query.Get("search"),
		tab:         auditTab(query.Get("tab")),
		eventTypes:  splitEventTypes(query["event_type"]),
		httpMethod:  strings.ToUpper(query.Get("http_method")),
		onlyErrors:  strings.EqualFold(query.Get("is_error"), "true"),
		via:         query.Get("via"),
		userID:      optionalInt(query.Get("user_id")),
		projectID:   optionalInt(query.Get("project_id")),
		projectGUID: optionalGUID(query.Get("project_id")),
		traceID:     query.Get("trace_id"),
		entityName:  query.Get("entity_name"),
		action:      query.Get("action"),
		dateFrom:    optionalTime(query.Get("date_from")),
		dateTo:      optionalTime(query.Get("date_to")),
		durationMin: optionalFloat(query.Get("duration_min")),
		durationMax: optionalFloat(query.Get("duration_max")),
	}
}

// parseAuditRequest is parseAuditFilters for a handler. A window whose
// date_from is later than its date_to is answered with 400
// invalid_date_range, and ok is false so the handler returns (legacy issue
// 6738). Before this the reversed window reached the SQL as it was, every
// range condition matched nothing, and the page showed an empty audit trail
// that looked like a quiet period.
//
// An event_type outside the vocabulary and the legacy types answers 400
// audit.event_type_unknown (ADR-0058 E10.8, issue 3646), for the same
// reason: a misspelt type matched no row and read as a quiet period. So does
// an unknown `via` (400 audit.via_unknown).
func parseAuditRequest(w http.ResponseWriter, r *http.Request) (auditFilters, bool) {
	filters := parseAuditFilters(r)
	// A project that is neither a number nor a canonical GUID selects nothing;
	// ignoring it would show every project's rows.
	if raw := r.URL.Query().Get("project_id"); raw != "" && filters.projectID == nil && filters.projectGUID == nil {
		apierr.Write(w, apierr.BadRequest("project_id must be a project number or a GUID in lower case with hyphens"))
		return auditFilters{}, false
	}
	if reversedDateRange(filters.dateFrom, filters.dateTo) {
		writeInvalidDateRange(w)
		return auditFilters{}, false
	}
	if !filterableEventTypes(filters.eventTypes) {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuditEventTypeUnknown, nil))
		return auditFilters{}, false
	}
	switch filters.via {
	case "", auditViaAnyAgent, string(audit.ViaMCP), string(audit.ViaAssistant):
	default:
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuditViaUnknown, nil))
		return auditFilters{}, false
	}
	return filters, true
}

// filterableEventTypes reports whether every requested type is one the
// event-type read answers (audit.FilterableEventType).
func filterableEventTypes(types []string) bool {
	for _, eventType := range types {
		if !audit.FilterableEventType(eventType) {
			return false
		}
	}
	return true
}

// auditDefaultWindow is the window the Audit Trail listings and the project
// activity read apply when a request names neither date_from nor date_to
// (ADR-0058 E11.6a, issue 2486): the 30 days up to the next UTC midnight. Without it such a read
// counted and grouped the whole retained history (up to 365 days). An
// explicit date, either bound, is taken as it is; the response states the
// window it applied.
const auditDefaultWindow = 30 * 24 * time.Hour

// auditWindow is the window a read applied, as the response states it. A
// bound is null when the request left that side open.
type auditWindow struct {
	DateFrom *time.Time `json:"date_from"`
	DateTo   *time.Time `json:"date_to"`
}

// defaultAuditWindow fills both bounds with the default window ending at
// now (UTC) when neither is given, and returns the window either way; given
// bounds are returned as they were parsed.
func defaultAuditWindow(from, to **time.Time, now time.Time) auditWindow {
	if *from == nil && *to == nil {
		// Anchored to UTC days, not to the instant: the window ends at the
		// next UTC midnight, so every page an offset-paginated caller reads
		// during one day gets the same window. A caller paging across
		// midnight pins the stated window on its follow-up pages.
		y, m, d := now.UTC().Date()
		end := time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
		start := end.Add(-auditDefaultWindow)
		*from, *to = &start, &end
	}
	return auditWindow{DateFrom: *from, DateTo: *to}
}

// reversedDateRange reports a window whose start is later than its end. A
// missing bound is an open window, never a reversed one, and an equal start and
// end is an empty window, not an invalid one.
func reversedDateRange(from, to *time.Time) bool {
	return from != nil && to != nil && from.After(*to)
}

// writeInvalidDateRange answers a reversed window. The code is the one the
// analytics endpoints use for the same mistake, so one client check covers both.
func writeInvalidDateRange(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error": "date_from must not be later than date_to",
		"code":  "invalid_date_range",
	})
}

// auditTab reads the `tab` parameter (ADR-0058 E10.2): "user" or "system",
// anything else no tab.
func auditTab(raw string) audit.AuditTab {
	switch tab := audit.AuditTab(strings.ToLower(strings.TrimSpace(raw))); tab {
	case audit.TabUser, audit.TabSystem:
		return tab
	}
	return ""
}

// tabCondition restricts the rows to one Audit Trail tab. The system tab is
// the system types of the vocabulary (audit.SystemEventTypes); the user tab
// is every OTHER type, so a type no tab names (a new writer's, or a legacy
// type such as llm stored by an earlier runtime) is shown on the user tab
// rather than on none. An explicit event_type filter still applies on top.
func (f auditFilters) tabCondition(alias string, args *argList) string {
	switch f.tab {
	case audit.TabSystem:
		return fmt.Sprintf("%s.event_type = ANY(%s)", alias, args.add(audit.SystemEventTypes()))
	case audit.TabUser:
		return fmt.Sprintf("NOT (%s.event_type = ANY(%s))", alias, args.add(audit.SystemEventTypes()))
	}
	return ""
}

// splitEventTypes accepts the legacy comma-separated list, and the parameter
// repeated (ADR-0058 E10.8). The page sends one type, or none and `tab`
// instead; an older client sends a tab's whole set.
func splitEventTypes(values []string) []string {
	var types []string
	for _, raw := range values {
		for part := range strings.SplitSeq(raw, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				types = append(types, trimmed)
			}
		}
	}
	return types
}

func optionalInt(raw string) *int64 {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &value
}

// optionalGUID reads a canonical GUID: lower case, with hyphens. Anything else
// is not one (the number form is read by optionalInt).
func optionalGUID(raw string) *uuid.UUID {
	value, err := uuid.Parse(raw)
	if err != nil || value.String() != raw {
		return nil
	}
	return &value
}

func optionalFloat(raw string) *float64 {
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &value
}

// optionalTime accepts what `Date.prototype.toISOString()` emits (the page's
// only format) as well as the offset-bearing and naive forms the legacy
// runtime's `datetime.fromisoformat` took, so an existing admin_ui client keeps working.
func optionalTime(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return &parsed
		}
	}
	return nil
}

// argList accumulates bound parameters and hands out their `$n` placeholders,
// so a condition can never disagree with its argument's position.
type argList struct {
	values []any
}

func (a *argList) add(value any) string {
	a.values = append(a.values, value)
	return "$" + strconv.Itoa(len(a.values))
}

// conditions renders the filter set as SQL predicates against `alias`;
// `email` is the expression of the row's email (auditIdentity.email).
//
// `includeDuration` is false for the trace endpoints: there, `duration_min` /
// `duration_max` describe the duration of the whole TRACE, which only exists
// after the per-trace aggregation, so applying them to individual spans here
// would silently filter on the wrong quantity.
func (f auditFilters) conditions(alias, email string, args *argList, includeDuration bool) []string {
	var where []string
	if f.search != "" {
		where = append(where, searchCondition(alias, email, f.search, args))
	}
	if condition := f.tabCondition(alias, args); condition != "" {
		where = append(where, condition)
	}
	if len(f.eventTypes) > 0 {
		where = append(where, fmt.Sprintf("%s.event_type = ANY(%s)", alias, args.add(f.eventTypes)))
	}
	if f.httpMethod != "" {
		where = append(where, fmt.Sprintf("%s.http_method = %s", alias, args.add(f.httpMethod)))
	}
	if f.onlyErrors {
		where = append(where, fmt.Sprintf("%s.is_error IS TRUE", alias))
	}
	switch f.via {
	case "":
	case auditViaAnyAgent:
		where = append(where, alias+".via IS NOT NULL")
	default:
		where = append(where, fmt.Sprintf("%s.via = %s", alias, args.add(f.via)))
	}
	if f.userID != nil {
		where = append(where, fmt.Sprintf("%s.user_id = %s", alias, args.add(*f.userID)))
	}
	if f.projectID != nil {
		where = append(where, fmt.Sprintf("%s.project_id = %s", alias, args.add(*f.projectID)))
	}
	if f.projectGUID != nil {
		where = append(where, fmt.Sprintf("%s.project_guid = %s::uuid", alias, args.add(f.projectGUID.String())))
	}
	if f.traceID != "" {
		where = append(where, traceCondition(alias, f.traceID, args))
	}
	if f.entityName != "" {
		where = append(where, fmt.Sprintf("%s.entity_name ILIKE %s", alias, args.add("%"+f.entityName+"%")))
	}
	if f.action != "" {
		where = append(where, fmt.Sprintf("%s.action ILIKE %s", alias, args.add("%"+f.action+"%")))
	}
	where = append(where, f.rangeConditions(alias, args, includeDuration)...)
	return where
}

// searchCondition is the free-text search (ADR-0058 E10.4a, E11.1a): the
// action, the entity name, the HTTP route and the email the row resolves to
// at read time, and nothing else, so the search box can name what it
// searches. tool_name and model_name are not searched: no writer fills them.
// The term's `%`, `_` and `\` match themselves, so `%` finds a literal per
// cent sign rather than every row.
func searchCondition(alias, email, term string, args *argList) string {
	pattern := args.add("%" + escapeLikePattern(term) + "%")
	return fmt.Sprintf(
		"(%[1]s.action ILIKE %[2]s OR %[1]s.entity_name ILIKE %[2]s OR %[1]s.http_route ILIKE %[2]s OR (%[3]s) ILIKE %[2]s)",
		alias, pattern, email)
}

func (f auditFilters) rangeConditions(alias string, args *argList, includeDuration bool) []string {
	var where []string
	if f.dateFrom != nil {
		where = append(where, fmt.Sprintf("%s.timestamp >= %s", alias, args.add(*f.dateFrom)))
	}
	if f.dateTo != nil {
		where = append(where, fmt.Sprintf("%s.timestamp <= %s", alias, args.add(*f.dateTo)))
	}
	if includeDuration && f.durationMin != nil {
		where = append(where, fmt.Sprintf("%s.duration_ms >= %s", alias, args.add(*f.durationMin)))
	}
	if includeDuration && f.durationMax != nil {
		where = append(where, fmt.Sprintf("%s.duration_ms < %s", alias, args.add(*f.durationMax)))
	}
	return where
}

// untracedTraceKeyPrefix keys the trace of a row stored without a trace id
// (traceKeySQL): 'row-' and the row id. Real trace ids are hex.
const untracedTraceKeyPrefix = "row-"

// traceCondition filters to one trace. A 'row-<id>' key (an untraced row's
// one-span trace, as the trace reads list it) matches that row when it has no
// trace id, and a trace id spelled the same way, should one exist; anything
// else is a trace id. Both arms are index lookups (trace_id, primary key).
func traceCondition(alias, traceID string, args *argList) string {
	if raw, ok := strings.CutPrefix(traceID, untracedTraceKeyPrefix); ok {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == raw {
			return fmt.Sprintf("(%[1]s.trace_id = %[2]s OR (%[1]s.trace_id IS NULL AND %[1]s.id = %[3]s))",
				alias, args.add(traceID), args.add(id))
		}
	}
	return fmt.Sprintf("%s.trace_id = %s", alias, args.add(traceID))
}

// whereClause joins predicates, or renders TRUE when there are none, so a
// caller never has to branch on "did any filter apply".
func whereClause(conditions []string) string {
	if len(conditions) == 0 {
		return "TRUE"
	}
	return strings.Join(conditions, " AND ")
}

/* ── ordering ───────────────────────────────────────────────────────────── */

// sortableSpanColumns mirrors audit.py's `_SORT_WHITELIST`. The value is
// interpolated into the ORDER BY, so this map is also what keeps the query
// injection-free; an unknown `sort_by` falls back to `timestamp`. It has no
// `user_email`: that sorts on the email resolved at read time, which only
// spanSortColumns can add.
var sortableSpanColumns = map[string]string{
	"timestamp":   "e.timestamp",
	"event_type":  "e.event_type",
	"action":      "e.action",
	"http_method": "e.http_method",
	"status_code": "e.status_code",
	"duration_ms": "e.duration_ms",
	"project_id":  "e.project_id",
	"entity_name": "e.entity_name",
}

// spanSortColumns is sortableSpanColumns with `user_email` bound to the
// email expression of this read.
func spanSortColumns(email string) map[string]string {
	columns := maps.Clone(sortableSpanColumns)
	columns["user_email"] = "(" + email + ")"
	return columns
}

// sortableTraceColumns mirrors audit_traces.py's `_SORT_WHITELIST`.
var sortableTraceColumns = map[string]string{
	"start_time":  "a.start_time",
	"duration_ms": "a.duration_ms",
	"span_count":  "a.span_count",
	"user_email":  "a.user_email",
	"project_id":  "a.project_id",
}

// orderBy resolves `sort_by`/`sort_order` against an allow-list and appends
// `tiebreak` as a final, always-unique sort key.
//
// The tiebreaker is a DELIBERATE addition to the legacy original, not a porting
// slip. `ORDER BY timestamp DESC` alone is not a total order — audit rows are
// written in bursts and ties are common — and PostgreSQL is free to return tied
// rows in a different order for each LIMIT/OFFSET page. That makes rows repeat
// on one page and vanish from another while paging through an unchanged table.
func orderBy(sortBy, sortOrder string, columns map[string]string, fallback, tiebreak string) string {
	column, ok := columns[sortBy]
	if !ok {
		column = columns[fallback]
	}
	direction := "DESC"
	if strings.EqualFold(sortOrder, "asc") {
		direction = "ASC"
	}
	// NULLS LAST in both directions: a NULL duration or status code is "no
	// value", and sorting it above every real one buries the rows being sought.
	return fmt.Sprintf("%s %s NULLS LAST, %s %s", column, direction, tiebreak, direction)
}

/* ── heatmap bucketing ──────────────────────────────────────────────────── */

// heatmapBands are the duration bands, indexed exactly as the SQL CASE below
// and as audit_heatmap.py's `_BAND_LABELS`. The client maps these labels back
// to [min,max) millisecond bounds when a cell is clicked, so the strings are
// part of the contract.
var heatmapBands = []string{"<10ms", "10-100ms", "100ms-1s", "1-10s", ">10s"}

// bandExpression buckets `column` into heatmapBands' indices. `column` is
// always a literal built here, never request data.
func bandExpression(column string) string {
	return fmt.Sprintf(
		"CASE WHEN %[1]s < 10 THEN 0 WHEN %[1]s < 100 THEN 1 WHEN %[1]s < 1000 THEN 2 WHEN %[1]s < 10000 THEN 3 ELSE 4 END",
		column)
}

type bucketInterval struct {
	seconds int64
	label   string
}

// heatmapIntervals mirrors audit_heatmap.py's `_INTERVAL_TABLE`: the first
// entry whose threshold covers the requested range wins.
var heatmapIntervals = []struct {
	thresholdSeconds int64
	interval         bucketInterval
}{
	{3600, bucketInterval{60, "1min"}},
	{6 * 3600, bucketInterval{300, "5min"}},
	{24 * 3600, bucketInterval{900, "15min"}},
	{7 * 86400, bucketInterval{3600, "1h"}},
	{30 * 86400, bucketInterval{14400, "4h"}},
}

var defaultHeatmapInterval = bucketInterval{86400, "1d"}

func pickInterval(rangeSeconds int64) bucketInterval {
	for _, candidate := range heatmapIntervals {
		if rangeSeconds <= candidate.thresholdSeconds {
			return candidate.interval
		}
	}
	return defaultHeatmapInterval
}

// maxHeatmapBuckets caps the response size. Past 30 days the bucket width stops
// growing (1 day), so the slot count grows without bound with the requested
// range — a 500-year `date_from` would otherwise ask this handler to build ~1M
// slots × 5 bands in memory. The legacy runtime has no such cap.
const maxHeatmapBuckets = 5000

// bucketExpression floors `column`'s epoch seconds to the interval grid.
// `interval.seconds` comes from the fixed table above, never from the request.
func bucketExpression(column string, interval bucketInterval) string {
	return fmt.Sprintf("(FLOOR(EXTRACT(EPOCH FROM %s) / %d) * %d)::bigint", column, interval.seconds, interval.seconds)
}

// timeSlots enumerates the full requested range on the bucket grid, so a period
// with no events still renders as an empty column rather than being skipped and
// silently compressing the time axis.
func timeSlots(from, to time.Time, interval bucketInterval) []int64 {
	first := floorToInterval(from.Unix(), interval.seconds)
	last := floorToInterval(to.Unix(), interval.seconds)
	slots := make([]int64, 0, (last-first)/interval.seconds+1)
	for slot := first; slot <= last; slot += interval.seconds {
		slots = append(slots, slot)
	}
	return slots
}

// floorToInterval rounds towards negative infinity, unlike Go's truncating
// integer division, so a pre-1970 timestamp lands in the bucket that CONTAINS
// it rather than the one after it — matching the SQL FLOOR() above.
func floorToInterval(epoch, interval int64) int64 {
	bucket := epoch / interval
	if epoch%interval != 0 && epoch < 0 {
		bucket--
	}
	return bucket * interval
}

// heatmapSeries renders the counted cells as the nivo-shaped series array the
// client consumes: bands from slowest to fastest (so ">10s" is the top row),
// each with one point per time slot. A slot with no events carries `y: null`,
// which the client renders as an empty cell rather than as a zero.
func heatmapSeries(counts map[[2]int64]int64, slots []int64) []map[string]any {
	series := make([]map[string]any, 0, len(heatmapBands))
	for band := len(heatmapBands) - 1; band >= 0; band-- {
		points := make([]map[string]any, 0, len(slots))
		for _, slot := range slots {
			var value any
			if count, ok := counts[[2]int64{slot, int64(band)}]; ok {
				value = count
			}
			points = append(points, map[string]any{"x": slot, "y": value})
		}
		series = append(series, map[string]any{"id": heatmapBands[band], "data": points})
	}
	return series
}
