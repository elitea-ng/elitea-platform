// Package security serves the read API of the security signal ledger
// (ADR-0058 decision 8 and decision 9, story E5.2a, issue 2404) on two
// browser-facing surfaces that share one handler:
//
//	GET /api/v2/console/security_signals
//	GET /api/v2/console/security_signals/{signal_id}
//	    the admin console: every project and the platform partition;
//	    central security.signals.view (administration mode)
//	GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}
//	GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/{signal_id}
//	    one project: that project's partition only;
//	    security.signals.project.view resolved in the project
//
// The router applies those gates. The partition a read may see is derived
// here from the surface the gate admitted, never from a parameter: the
// project surface filters by the path project in SQL, so a signal of another
// project, or of the platform partition, is not in its list and answers 404
// on its detail. A central caller may narrow with project_id.
//
// The ledger never holds a user id (ADR-0058 decision 7): an actor, a person
// target and a provenance author are subject surrogates, and these routes
// return them as stored. They never resolve one: re-identification is its
// own audited route behind security.signals.reidentify (E7.3, issue 2431).
//
// Reads change nothing, so the admin audit middleware writes no row for
// them (it audits state changes only).
package security

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The route patterns, relative to their /api/v2/console and
// /api/v2/elitea_core groups.
const (
	AdminListPath   = "/security_signals"
	AdminDetailPath = "/security_signals/{signal_id}"
	// ClientDetailPath is the same read at the address native apps use: it
	// names neither the console nor an administration mode.
	ClientDetailPath  = "/security_signals/{signal_id}"
	ProjectListPath   = "/security_signals/prompt_lib/{projectID}"
	ProjectDetailPath = "/security_signals/prompt_lib/{projectID}/{signal_id}"
)

// The permissions of the two surfaces (shared 0327, ADR-0058 decision 8).
const (
	PermissionView        = adminaccess.SecuritySignalsView
	PermissionProjectView = adminaccess.SecuritySignalsProjectView
)

// Page sizes.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Actor roles (ADR-0058 decision 3): the actor did the thing (subject), or
// the actor's run met the thing (affected). An affected actor is never shown
// as the source.
const (
	ActorRoleSubject  = "subject"
	ActorRoleAffected = "affected"
)

// Handler serves both surfaces.
type Handler struct {
	store Store
	// refs mints a detail's evidence reference (E5.4b); nil mints none.
	refs *EvidenceReferences
}

// NewHandler builds the handler. A nil store (no database) answers 503.
func NewHandler(store Store) *Handler {
	if p, ok := store.(*PostgresStore); ok && p == nil {
		store = nil
	}
	return &Handler{store: store}
}

// AdminList lists the signals of every partition, or of the project_id
// filter.
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	q, ok := parseQuery(w, r, true)
	if !ok {
		return
	}
	h.list(w, r, q)
}

// ProjectList lists the signals of the path project's partition.
func (h *Handler) ProjectList(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	q, ok := parseQuery(w, r, false)
	if !ok {
		return
	}
	q.ProjectID = &projectID
	h.list(w, r, q)
}

// AdminDetail reads one signal of any partition.
func (h *Handler) AdminDetail(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	h.detail(w, r, nil)
}

// ProjectDetail reads one signal of the path project's partition; any other
// signal answers 404.
func (h *Handler) ProjectDetail(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	h.detail(w, r, &projectID)
}

func (h *Handler) ready(w http.ResponseWriter) bool {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return false
	}
	return true
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, q Query) {
	pageSize := q.Limit
	q.Limit = pageSize + 1
	var records []Record
	var err error
	if !q.NoMatch {
		records, err = h.store.List(r.Context(), q)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal list failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signals")
		return
	}
	out := SignalList{Signals: make([]SignalSummary, 0, min(len(records), pageSize))}
	for i, record := range records {
		if i == pageSize {
			last := records[i-1]
			next := encodeCursor(Cursor{Time: last.OccurredAt, ID: last.ID})
			out.NextCursor = &next
			break
		}
		view, err := decode(record)
		if err != nil {
			// One row that does not decode must not make every page
			// unreadable: it is logged by its ledger id and left out. The
			// cursor still moves past it (it is built from the stored row).
			slog.ErrorContext(r.Context(), "security signal row does not decode; left out of the list",
				"ledger_id", record.ID, "err", err)
			continue
		}
		out.Signals = append(out.Signals, view.summary())
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request, projectID *objectids.ProjectID) {
	id, err := uuid.Parse(chi.URLParam(r, "signal_id"))
	if err != nil {
		// Not a signal id: nothing to find, in any partition.
		apierr.WriteStatus(w, http.StatusNotFound, "security signal not found")
		return
	}
	record, err := h.store.Get(r.Context(), id.String(), projectID)
	if errors.Is(err, ErrNotFound) {
		apierr.WriteStatus(w, http.StatusNotFound, "security signal not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal read failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal")
		return
	}
	view, err := decode(record)
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal row does not decode", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal")
		return
	}
	out := view.detail()
	h.evidenceReference(r, &out, record.ID, projectID)
	writeJSON(w, http.StatusOK, out)
}

func pathProject(w http.ResponseWriter, r *http.Request) (objectids.ProjectID, bool) {
	projectID, err := objectids.ParseProjectID(chi.URLParam(r, "projectID"))
	if err != nil || projectID.IsZero() {
		// A number, or the nil GUID, answers like an unknown project.
		apierr.WriteStatus(w, http.StatusNotFound, "project not found")
		return objectids.ProjectID{}, false
	}
	return projectID, true
}

var severities = []string{"info", "low", "medium", "high", "critical"}

var confidenceRanks = map[string]int{"low": 0, "medium": 1, "high": 2}

// parseQuery reads the list filters. central says whether project_id may
// narrow the read; on the project surface the partition is the path's.
func parseQuery(w http.ResponseWriter, r *http.Request, central bool) (Query, bool) {
	values := r.URL.Query()
	q := Query{Limit: DefaultPageSize}
	fail := func(message string) (Query, bool) {
		apierr.WriteStatus(w, http.StatusBadRequest, message)
		return Query{}, false
	}
	if raw := values.Get("project_id"); raw != "" {
		if !central {
			return fail("project_id is not a filter of a project's signals")
		}
		// A value that is not a GUID answers like an unknown project: an empty list.
		if id, err := objectids.ParseProjectID(raw); err != nil {
			q.NoMatch = true
		} else {
			q.ProjectID = &id
		}
	}
	if raw := values.Get("include_platform"); raw != "" {
		if !central {
			return fail("include_platform is not a filter of a project's signals")
		}
		include, err := strconv.ParseBool(raw)
		if err != nil {
			return fail("include_platform must be true or false")
		}
		q.IncludePlatform = include
		// An id that is no GUID matches no project, but the platform it is asked with still answers.
		if include {
			q.NoMatch = false
		}
	}
	for name, target := range map[string]**time.Time{"since": &q.Since, "until": &q.Until} {
		if raw := values.Get(name); raw != "" {
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return fail(name + " must be an RFC 3339 time")
			}
			*target = &at
		}
	}
	if q.Since != nil && q.Until != nil && !q.Until.After(*q.Since) {
		return fail("until must be after since")
	}
	if q.Category = values.Get("category"); len(q.Category) > 64 {
		return fail("category is too long")
	}
	if q.Type = values.Get("type"); len(q.Type) > 128 {
		return fail("type is too long")
	}
	for _, raw := range values["severity"] {
		for _, s := range strings.Split(raw, ",") {
			if !slices.Contains(severities, s) {
				return fail("severity must be one of info, low, medium, high, critical")
			}
			if !slices.Contains(q.Severities, s) {
				q.Severities = append(q.Severities, s)
			}
		}
	}
	if raw := values.Get("min_confidence"); raw != "" {
		rank, ok := confidenceRanks[raw]
		if !ok {
			return fail("min_confidence must be one of low, medium, high")
		}
		q.MinConfidence = &rank
	}
	if raw := values.Get("agent_id"); raw != "" {
		if id, err := objectids.ParseApplicationID(raw); err != nil || id.IsZero() {
			q.NoMatch = true
		} else {
			q.AgentID = &id
		}
	}
	switch q.ActorRole = values.Get("actor_role"); q.ActorRole {
	case "", ActorRoleSubject, ActorRoleAffected:
	default:
		return fail("actor_role must be subject or affected")
	}
	// The current triage state (E5.5a, issue 2407): new is a signal no
	// review names.
	if q.TriageState = values.Get("triage_state"); q.TriageState != "" && !slices.Contains(TriageFilters, q.TriageState) {
		return fail("triage_state must be one of open, new, acknowledged, resolved, false_positive")
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxPageSize {
			return fail("limit must be between 1 and 200")
		}
		q.Limit = n
	}
	if raw := values.Get("cursor"); raw != "" {
		c, ok := decodeCursor(raw)
		if !ok {
			return fail("cursor is not one this list returned")
		}
		q.After = &c
	}
	return q, true
}

func encodeCursor(c Cursor) string {
	raw := strconv.FormatInt(c.Time.UnixMicro(), 10) + "." + strconv.FormatInt(c.ID, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (Cursor, bool) {
	if len(s) > 64 {
		return Cursor{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, false
	}
	at, id, ok := strings.Cut(string(raw), ".")
	if !ok {
		return Cursor{}, false
	}
	micros, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return Cursor{}, false
	}
	rowID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || rowID <= 0 {
		return Cursor{}, false
	}
	return Cursor{Time: time.UnixMicro(micros).UTC(), ID: rowID}, true
}

// decoded is a stored row with its chained form read.
type decoded struct {
	record    Record
	canonical securitysignal.Canonical
}

func decode(record Record) (decoded, error) {
	var c securitysignal.Canonical
	if err := json.Unmarshal(record.Canonical, &c); err != nil {
		return decoded{}, err
	}
	return decoded{record: record, canonical: c}, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
