package adminaccess

// Which narrow role would cover an administrator's recent actions (ADR-0059
// decision 4, "What is not automatic"; story R3.16, issue 2620):
//
//	GET /api/v2/console/access/roles/{user_id}/suggestion
//
// From the person's administration-mode audit rows of the last 90 days, the
// permissions those actions needed and the smallest set of built-in narrow
// roles that holds them (registry.SuggestNarrowRoles). It changes nothing:
// no route assigns a role from it.
//
// What it reads, and what it does not:
//
//   - The rows of centry.audit_events with the person's user_id, in the
//     period, that resolved the administration mode (acting_roles is set),
//     except the refusals for lack of authority (401, 403): a refused
//     request needed nothing that a narrow role must hold.
//   - The latest suggestionRowCap rows only, newest first, on the index of
//     user_id: the route cannot load the audit table. A capped answer says
//     so (`truncated`) and gives the time of the oldest row it read.
//   - The audit trail records changes and refusals, not successful reads
//     (internal/api/middleware/audit.go, decision 2). The answer is about
//     what the person changed; it says so in `reads_recorded`.
//
// The answer names routes, methods, action labels and permissions. It never
// names a request body, a target or an entity.
//
// The route reads another administrator's audit history, so it needs the
// audit trail permission (models.admin.audit_trail.view) as well as the gate
// of the Access reads (router.go).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// SuggestionPath is the route, relative to the /api/v2/console group.
const SuggestionPath = "/access/roles/{user_id}/suggestion"

// The bounds of one suggestion.
const (
	suggestionPeriodDays = 90
	suggestionRowCap     = 5000
)

// RecentActions is what the audit trail recorded for one person.
type RecentActions struct {
	// Found is false when no account has the id.
	Found bool
	// Actions are the rows read, grouped by (method, route, action).
	Actions []registry.RecordedAction
	// Truncated is true when the period holds more rows than were read.
	Truncated bool
	// Oldest is the time of the oldest row read, nil when none was.
	Oldest *time.Time
}

// SuggestionReader reads the recent actions of one person.
type SuggestionReader interface {
	RecentActions(ctx context.Context, userID objectids.UserID, since time.Time, limit int) (RecentActions, error)
}

// SuggestionHandler serves the route.
type SuggestionHandler struct {
	reader SuggestionReader
	now    func() time.Time
}

// NewSuggestionHandler returns the handler. A nil reader answers 503.
func NewSuggestionHandler(reader SuggestionReader) *SuggestionHandler {
	return &SuggestionHandler{reader: reader, now: time.Now}
}

// Register mounts the route on the /api/v2/console router, behind middlewares.
func (h *SuggestionHandler) Register(r chi.Router, middlewares ...func(http.Handler) http.Handler) {
	r.With(middlewares...).Get(SuggestionPath, h.Suggest)
}

type suggestedRoleBody struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

type suggestedActionBody struct {
	Method      string   `json:"method"`
	Route       string   `json:"route"`
	Action      string   `json:"action"`
	Permissions []string `json:"permissions"`
	Count       int      `json:"count"`
}

type suggestionBody struct {
	UserID        objectids.UserID      `json:"user_id"`
	PeriodDays    int                   `json:"period_days"`
	Since         time.Time             `json:"since"`
	RowCap        int                   `json:"row_cap"`
	Truncated     bool                  `json:"truncated"`
	OldestAction  *time.Time            `json:"oldest_action"`
	ReadsRecorded bool                  `json:"reads_recorded"`
	Actions       int                   `json:"actions"`
	State         string                `json:"state"`
	Roles         []suggestedRoleBody   `json:"roles"`
	Permissions   []string              `json:"permissions"`
	Outside       []suggestedActionBody `json:"outside"`
	Unknown       []suggestedActionBody `json:"unknown"`
}

// Suggest serves GET /console/access/roles/{user_id}/suggestion.
func (h *SuggestionHandler) Suggest(w http.ResponseWriter, r *http.Request) {
	userID, parsed := objectids.Param[objectids.UserID](chi.URLParam(r, "user_id"))
	if !parsed {
		apierr.WriteStatus(w, http.StatusNotFound, "no such user")
		return
	}
	if h.reader == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the audit trail is not configured")
		return
	}
	since := h.now().UTC().AddDate(0, 0, -suggestionPeriodDays)
	recent, err := h.reader.RecentActions(r.Context(), userID, since, suggestionRowCap)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled) {
			return
		}
		slog.ErrorContext(r.Context(), "admin access: the recent actions could not be read", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "the recent actions could not be read")
		return
	}
	if !recent.Found {
		apierr.WriteStatus(w, http.StatusNotFound, "no such user")
		return
	}
	suggestion := registry.SuggestNarrowRoles(recent.Actions)
	body := suggestionBody{
		UserID: userID, PeriodDays: suggestionPeriodDays, Since: since,
		RowCap: suggestionRowCap, Truncated: recent.Truncated, OldestAction: recent.Oldest,
		ReadsRecorded: false, Actions: suggestion.Actions, State: suggestion.State,
		Roles:       make([]suggestedRoleBody, 0, len(suggestion.Roles)),
		Permissions: suggestion.Permissions,
		Outside:     actionBodies(suggestion.Outside),
		Unknown:     actionBodies(suggestion.Unknown),
	}
	for _, role := range suggestion.Roles {
		body.Roles = append(body.Roles, suggestedRoleBody{Name: role.Name, DisplayName: role.DisplayName})
	}
	writeJSON(w, body)
}

func actionBodies(items []registry.SuggestedAction) []suggestedActionBody {
	out := make([]suggestedActionBody, 0, len(items))
	for _, item := range items {
		permissions := item.Permissions
		if permissions == nil {
			permissions = []string{}
		}
		out = append(out, suggestedActionBody{
			Method: item.Method, Route: item.Route, Action: item.Action,
			Permissions: permissions, Count: item.Count,
		})
	}
	return out
}

// PostgresSuggestions reads the recent actions from centry.audit_events.
type PostgresSuggestions struct {
	pool registry.Querier
}

// NewPostgresSuggestions returns the reader.
func NewPostgresSuggestions(pool registry.Querier) *PostgresSuggestions {
	return &PostgresSuggestions{pool: pool}
}

// RecentActions reads at most limit rows of the person, newest first, and
// groups them. The predicate is on user_id and the time (ix_audit_events_user_ts,
// shared 0345), and the inner LIMIT bounds the rows scanned for the grouping.
func (p *PostgresSuggestions) RecentActions(ctx context.Context, userID objectids.UserID, since time.Time, limit int) (RecentActions, error) {
	var found bool
	if err := p.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`, userID).Scan(&found); err != nil {
		return RecentActions{}, fmt.Errorf("read the user: %w", err)
	}
	recent := RecentActions{Found: found, Actions: []registry.RecordedAction{}}
	if !found {
		return recent, nil
	}
	var present bool
	if err := p.pool.QueryRow(ctx, `
SELECT to_regclass('centry.audit_events') IS NOT NULL
   AND EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'acting_roles')`).
		Scan(&present); err != nil {
		return RecentActions{}, fmt.Errorf("look for the audit trail: %w", err)
	}
	if !present {
		return recent, nil
	}
	rows, err := p.pool.Query(ctx, `
WITH latest AS (
    SELECT COALESCE(http_method, '') AS method, COALESCE(http_route, '') AS route,
           action, timestamp,
           row_number() OVER (ORDER BY timestamp DESC, id DESC) AS position
    FROM centry.audit_events
    WHERE user_guid = $1
      AND timestamp >= $2
      AND acting_roles IS NOT NULL
      AND COALESCE(status_code, 0) NOT IN (401, 403)
    ORDER BY timestamp DESC, id DESC
    LIMIT $3 + 1
), kept AS (
    SELECT * FROM latest WHERE position <= $3
)
SELECT method, route, action, count(*)::int, min(timestamp),
       (SELECT count(*) FROM latest) > $3
FROM kept
GROUP BY method, route, action
ORDER BY method, route, action`, userID, since, limit)
	if err != nil {
		return RecentActions{}, fmt.Errorf("read the recent actions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			action registry.RecordedAction
			oldest time.Time
		)
		if err := rows.Scan(&action.Method, &action.Route, &action.Action, &action.Count, &oldest, &recent.Truncated); err != nil {
			return RecentActions{}, fmt.Errorf("read the recent actions: %w", err)
		}
		if recent.Oldest == nil || oldest.Before(*recent.Oldest) {
			at := oldest.UTC()
			recent.Oldest = &at
		}
		recent.Actions = append(recent.Actions, action)
	}
	if err := rows.Err(); err != nil {
		return RecentActions{}, fmt.Errorf("read the recent actions: %w", err)
	}
	return recent, nil
}
