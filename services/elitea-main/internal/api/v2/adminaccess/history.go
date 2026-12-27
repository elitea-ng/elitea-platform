package adminaccess

// The Access history (ADR-0059 decision 4, "What changes on upgrade", and
// decision 8, "Grant history" and "Reading it"; stories R0.10b and R3.17,
// issues 2588 and 2621):
//
//	GET /api/v2/console/access/history
//
// One list, newest first, of four kinds of entry: a role assigned or removed
// (elitea_auth.admin_role_grants), an elevation (the ledger), a central
// override write (the admin audit rows with central_override) and a run of
// the access review export (the admin audit rows with entity_type
// access_review; issue 3188). The route is
// gated on access.roles.view or the names it narrows, like the other Access
// reads: names of people appear here, and nowhere a caller without that name
// reaches (decision 6).
//
// # The union is composed from registered sources
//
// A HistorySource answers one kind from the tables of the story that ships
// it. A kind whose tables do not exist yet has no source, so nothing is
// queried for it: there is no check of the database at request time. Each
// source pages by keyset on (time, id); the handler merges the sources, and
// at one instant the registration order of the sources decides, then the id.
//
// # What a caller may read of an elevation
//
// The reason CODE is on every elevation entry. The reason TEXT is only for a
// browser session whose person holds access.breakglass.review through a
// standing role, the rule of the elevation routes (elevations.go): a token, a
// native session, a sealed session and an elevation never read it here. The
// reason text of a central override is never read at all.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// AccessHistoryPath is the route, relative to the /api/v2/console group.
const AccessHistoryPath = "/access/history"

// The kinds of entry (v2.yaml AdministrationAccessHistoryEntry).
const (
	HistoryKindRoleGrant       = "role_grant"
	HistoryKindElevation       = "elevation"
	HistoryKindCentralOverride = "central_override"
	// HistoryKindAccessReviewExport is one run of the access review export
	// (issue 3188).
	HistoryKindAccessReviewExport = "access_review_export"
)

// The bounds of one read.
const (
	defaultAccessHistoryLimit = 50
	maxAccessHistoryLimit     = 200
	// maxAccessHistoryOffset bounds the older offset paging: each source
	// reads offset + limit rows. A reader further back uses the cursor.
	maxAccessHistoryOffset = 10_000
)

// HistoryFilter is what one read asks for. A nil pointer or a zero time does
// not filter.
type HistoryFilter struct {
	// UserID is the person an entry is about: the account whose role changed,
	// the person elevated, the writer of a central override, or the person who
	// ran an access review export.
	UserID *objectids.UserID
	// Role is a role name. Only role grants carry one.
	Role *string
	// From is the first instant of the period, To the first instant after it.
	From, To time.Time
	// ElevationReason says the caller may read an elevation's reason text.
	// The zero value withholds it.
	ElevationReason bool
}

// HistoryBound is where a source's page starts: below it, newest first.
type HistoryBound struct {
	// Open is the first page: no bound.
	Open bool
	// At is the instant of the position.
	At time.Time
	// ID bounds the entries AT that instant: those with a smaller id are on
	// the page. It is ignored when AllAt or Open is set; empty with AllAt
	// false leaves every entry of that instant out.
	ID string
	// AllAt keeps every entry of the instant At.
	AllAt bool
}

// HistoryEntry is one entry of a source.
type HistoryEntry struct {
	// At is the time the history orders by.
	At time.Time
	// ID is the entry's id within its source.
	ID string
	// Body is the wire shape of the entry, kind included.
	Body any
}

// HistorySource answers one kind of entry.
type HistorySource interface {
	Kind() string
	// Matches reports whether the source can have an entry for the filter.
	Matches(filter HistoryFilter) bool
	Count(ctx context.Context, filter HistoryFilter) (int64, error)
	// Page answers at most limit entries below bound, newest first by
	// (At, ID).
	Page(ctx context.Context, filter HistoryFilter, bound HistoryBound, limit int) ([]HistoryEntry, error)
	// ValidID reports whether id is an id of this source.
	ValidID(id string) bool
}

// StandingPermissionReader reports whether the person holds a permission
// through a standing role.
type StandingPermissionReader func(ctx context.Context, userID objectids.UserID, permission string) (bool, error)

// HistoryHandler serves the route.
type HistoryHandler struct {
	sources []HistorySource
	holds   StandingPermissionReader
}

// NewHistoryHandler returns the handler over the registered sources, in their
// order at one instant. No source answers 503. A nil reader withholds every
// elevation reason text.
func NewHistoryHandler(sources []HistorySource, holds StandingPermissionReader) *HistoryHandler {
	return &HistoryHandler{sources: sources, holds: holds}
}

// Register mounts the route on the /api/v2/console router behind the gate of the
// Access reads.
func (h *HistoryHandler) Register(r chi.Router, gate func(http.Handler) http.Handler) {
	r.With(gate).Get(AccessHistoryPath, h.History)
}

type accessHistoryBody struct {
	Total      int64   `json:"total"`
	Rows       []any   `json:"rows"`
	NextCursor *string `json:"next_cursor"`
}

// historyCursor is the position of the last entry of a page.
type historyCursor struct {
	at     time.Time
	source int
	id     string
}

type historyRequest struct {
	filter        HistoryFilter
	kind          string
	limit, offset int
	cursor        *historyCursor
}

// History answers one page of the history.
func (h *HistoryHandler) History(w http.ResponseWriter, r *http.Request) {
	if len(h.sources) == 0 {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	request, err := h.parse(r)
	if err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if request.kind == "" || request.kind == HistoryKindElevation {
		request.filter.ElevationReason, err = h.readsElevationReason(r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
	}
	body, err := h.page(ctx, request)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeElevationJSON(w, http.StatusOK, body)
}

func (h *HistoryHandler) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "admin access history: read", "error", err)
	apierr.WriteStatus(w, http.StatusInternalServerError, "failed to read the access history")
}

func (h *HistoryHandler) readsElevationReason(r *http.Request) (bool, error) {
	principal, ok := auth.UserFromContext(r.Context())
	if !ok || h.holds == nil || !ElevationCredentialAdmitted(principal.Credential()) {
		return false, nil
	}
	actor, ok := principal.OwningUserID()
	if !ok || !actor.Valid() {
		return false, nil
	}
	return h.holds(r.Context(), actor, registry.AccessBreakglassReview)
}

// historyRow is an entry with the registration order of its source.
type historyRow struct {
	HistoryEntry
	source int
}

// page merges one page of every source the request matches.
func (h *HistoryHandler) page(ctx context.Context, request historyRequest) (accessHistoryBody, error) {
	// One entry past the page says whether there is a next one.
	want := request.offset + request.limit + 1
	var total int64
	merged := []historyRow{}
	for index, source := range h.sources {
		if (request.kind != "" && request.kind != source.Kind()) || !source.Matches(request.filter) {
			continue
		}
		count, err := source.Count(ctx, request.filter)
		if err != nil {
			return accessHistoryBody{}, fmt.Errorf("count %s: %w", source.Kind(), err)
		}
		total += count
		entries, err := source.Page(ctx, request.filter, boundOf(request.cursor, index), want)
		if err != nil {
			return accessHistoryBody{}, fmt.Errorf("read %s: %w", source.Kind(), err)
		}
		for _, entry := range entries {
			merged = append(merged, historyRow{HistoryEntry: entry, source: index})
		}
	}
	// Stable: the entries of one source at one instant keep its id order.
	slices.SortStableFunc(merged, func(a, b historyRow) int {
		if order := b.At.Compare(a.At); order != 0 {
			return order
		}
		return a.source - b.source
	})
	merged = merged[min(request.offset, len(merged)):]
	body := accessHistoryBody{Total: total, Rows: []any{}}
	if len(merged) > request.limit {
		merged = merged[:request.limit]
		last := merged[len(merged)-1]
		cursor := encodeHistoryCursor(last.At, h.sources[last.source].Kind(), last.ID)
		body.NextCursor = &cursor
	}
	for _, row := range merged {
		body.Rows = append(body.Rows, row.Body)
	}
	return body, nil
}

// boundOf is the bound of the source at index under a cursor: the sources
// before the cursor's at one instant are already served, the ones after it are
// not.
func boundOf(cursor *historyCursor, index int) HistoryBound {
	if cursor == nil {
		return HistoryBound{Open: true}
	}
	bound := HistoryBound{At: cursor.at}
	switch {
	case index == cursor.source:
		bound.ID = cursor.id
	case index > cursor.source:
		bound.AllAt = true
	}
	return bound
}

// encodeHistoryCursor is `<unix microseconds>.<kind>.<id>`: the database holds
// microseconds, and no id holds a dot. The client treats it as opaque.
func encodeHistoryCursor(at time.Time, kind, id string) string {
	return strconv.FormatInt(at.UnixMicro(), 10) + "." + kind + "." + id
}

var errHistoryCursor = errors.New("cursor is not one this route answered")

func (h *HistoryHandler) decodeCursor(raw string) (*historyCursor, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errHistoryCursor
	}
	micros, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, errHistoryCursor
	}
	// A four-digit year, as every time this route answers: the database
	// refuses an instant far outside it, which would read as a server fault.
	at := time.UnixMicro(micros).UTC()
	if at.Year() < 1 || at.Year() > 9999 {
		return nil, errHistoryCursor
	}
	index := slices.IndexFunc(h.sources, func(source HistorySource) bool { return source.Kind() == parts[1] })
	if index < 0 || !h.sources[index].ValidID(parts[2]) {
		return nil, errHistoryCursor
	}
	return &historyCursor{at: at, source: index, id: parts[2]}, nil
}

// parse reads the query. Every error is safe to answer to the caller.
func (h *HistoryHandler) parse(r *http.Request) (historyRequest, error) {
	query := r.URL.Query()
	request := historyRequest{limit: defaultAccessHistoryLimit}
	var err error
	if request.limit, err = historyNumber(query.Get("limit"), defaultAccessHistoryLimit, 1, maxAccessHistoryLimit); err != nil {
		return request, fmt.Errorf("limit must be between 1 and %d", maxAccessHistoryLimit)
	}
	if request.offset, err = historyNumber(query.Get("offset"), 0, 0, maxAccessHistoryOffset); err != nil {
		return request, fmt.Errorf("offset must be between 0 and %d; page further with the cursor", maxAccessHistoryOffset)
	}
	if raw := query.Get("cursor"); raw != "" {
		if request.offset != 0 {
			return request, errors.New("give a cursor or an offset, not both")
		}
		if request.cursor, err = h.decodeCursor(raw); err != nil {
			return request, err
		}
	}
	if request.kind = query.Get("kind"); request.kind != "" {
		kinds := []string{HistoryKindRoleGrant, HistoryKindElevation, HistoryKindCentralOverride, HistoryKindAccessReviewExport}
		if !slices.Contains(kinds, request.kind) {
			return request, fmt.Errorf("kind must be one of %s", strings.Join(kinds, ", "))
		}
	}
	request.filter, err = historyFilterOf(query.Get("user_id"), query.Get("role"), query.Get("from"), query.Get("to"))
	return request, err
}

func historyFilterOf(user, role, from, to string) (HistoryFilter, error) {
	filter := HistoryFilter{}
	if user != "" {
		id, parsed := objectids.Param[objectids.UserID](user)
		if !parsed {
			return filter, errors.New("user_id must be the id of a user")
		}
		filter.UserID = &id
	}
	if trimmed := strings.TrimSpace(role); trimmed != "" {
		filter.Role = &trimmed
	}
	var err error
	if filter.From, err = historyTime("from", from); err != nil {
		return filter, err
	}
	if filter.To, err = historyTime("to", to); err != nil {
		return filter, err
	}
	if !filter.From.IsZero() && !filter.To.IsZero() && filter.From.After(filter.To) {
		return filter, errors.New("from must not be later than to")
	}
	return filter, nil
}

func historyNumber(raw string, fallback, low, high int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < low || value > high {
		return 0, errors.New("out of range")
	}
	return value, nil
}

func historyTime(name, raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 date and time", name)
	}
	return at, nil
}
