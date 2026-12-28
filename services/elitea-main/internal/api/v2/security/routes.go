package security

// The notification routes API (ADR-0058 decision 8 and decision 9, story
// E5.6d, issue 2673): who is told about which signals, on which channels.
//
//	GET    /api/v2/console/security_signal_routes              security.signals.view
//	POST   /api/v2/console/security_signal_routes              security.signals.manage
//	GET    /api/v2/console/security_signal_routes/{route_id}   security.signals.view
//	PUT    /api/v2/console/security_signal_routes/{route_id}   security.signals.manage
//	DELETE /api/v2/console/security_signal_routes/{route_id}   security.signals.manage
//
// The writes are `deny` under a break-glass elevation (decision 8 rule 7;
// the administration action table). Each write commits with a
// config.changed security audit event, and a change that deletes, empties
// or narrows a route raises platform.control_disabled (route_removed,
// route_narrowed) in the same transaction (notify.RouteManager). The
// default route cannot be deleted, and cannot be narrowed below the floor
// types (securitysignal.ValidateFloorRoute). The admin audit row of a write
// names the route and the fields that changed, never a recipient.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The routes paths, relative to /api/v2/console.
const (
	AdminRoutesPath = "/security_signal_routes"
	AdminRoutePath  = "/security_signal_routes/{route_id}"
)

// RouteService is what the routes API needs (notify.RouteManager).
type RouteService interface {
	List(ctx context.Context) ([]notify.Route, error)
	Get(ctx context.Context, id objectids.ObjectID) (notify.Route, error)
	Create(ctx context.Context, r notify.Route, authorID objectids.UserID) (notify.Route, error)
	Update(ctx context.Context, r notify.Route, authorID objectids.UserID) (notify.Route, error)
	Delete(ctx context.Context, id objectids.ObjectID, authorID objectids.UserID) error
}

// RoutesHandler serves the routes API.
type RoutesHandler struct {
	service RouteService
	// canManage tells a caller who may see the named recipients' user ids
	// (security.signals.manage) from a reader. Nil withholds them from
	// every read.
	canManage HoldsCentral
}

// NewRoutesHandler builds the handler. A nil service answers 503;
// canManage is the manage permission check of the reads.
func NewRoutesHandler(service RouteService, canManage HoldsCentral) *RoutesHandler {
	if m, ok := service.(*notify.RouteManager); ok && m == nil {
		service = nil
	}
	return &RoutesHandler{service: service, canManage: canManage}
}

// showsUserIDs answers whether the caller of a read sees the named
// recipients' user ids. A failed check withholds them.
func (h *RoutesHandler) showsUserIDs(r *http.Request) bool {
	if h.canManage == nil {
		return false
	}
	held, err := h.canManage(r, "")
	if err != nil {
		slog.WarnContext(r.Context(), "security signal routes: manage check failed; recipients withheld", "err", err)
		return false
	}
	return held
}

// readView is routeView for a read: user_count always, and the user ids
// only for a caller who may manage routes.
func readView(route notify.Route, showIDs bool) RouteView {
	v := routeView(route)
	n := len(v.Recipients.UserIDs)
	v.Recipients.UserCount = &n
	if !showIDs {
		v.Recipients.UserIDs = []objectids.UserID{}
	}
	return v
}

// MountAdmin registers the five routes: the reads behind view, the writes
// behind manage.
func (h *RoutesHandler) MountAdmin(r chi.Router, view, manage func(http.Handler) http.Handler) {
	r.With(view).Get(AdminRoutesPath, h.List)
	r.With(manage).Post(AdminRoutesPath, h.Create)
	r.With(view).Get(AdminRoutePath, h.Get)
	r.With(manage).Put(AdminRoutePath, h.Update)
	r.With(manage).Delete(AdminRoutePath, h.Delete)
}

// RouteRecipients is who a route reaches (v2.yaml
// SecuritySignalRouteRecipients): exactly one of the three kinds. Named
// users are user ids; the editor shows their names through the user lookup
// and never stores them.
type RouteRecipients struct {
	Kind       string             `json:"kind"`
	Permission *string            `json:"permission"`
	Roles      []string           `json:"roles"`
	UserIDs    []objectids.UserID `json:"user_ids"`
	// UserCount is how many named users the route reaches. A read sets it;
	// a write ignores it. A caller without security.signals.manage gets the
	// count and an empty user_ids: who receives security alerts is not shown
	// to a reader.
	UserCount *int `json:"user_count,omitempty"`
}

// RouteView is one route (v2.yaml SecuritySignalRoute).
type RouteView struct {
	ID                objectids.ObjectID    `json:"id"`
	Name              string                `json:"name"`
	Enabled           bool                  `json:"enabled"`
	IsDefault         bool                  `json:"is_default"`
	MinSeverity       string                `json:"min_severity"`
	MinConfidence     string                `json:"min_confidence"`
	Categories        []string              `json:"categories"`
	ProjectIDs        []objectids.ProjectID `json:"project_ids"`
	IncludePlatform   bool                  `json:"include_platform"`
	IncludeFloorTypes bool                  `json:"include_floor_types"`
	IncludeDerived    bool                  `json:"include_derived"`
	Recipients        RouteRecipients       `json:"recipients"`
	Channels          []string              `json:"channels"`
	RateCapPerHour    int                   `json:"rate_cap_per_hour"`
	DigestHourUTC     int                   `json:"digest_hour_utc"`
	CreatedAt         time.Time             `json:"created_at"`
	UpdatedAt         time.Time             `json:"updated_at"`
}

// RouteList is the list (v2.yaml SecuritySignalRouteList).
type RouteList struct {
	Routes []RouteView `json:"routes"`
	// FloorTypes are the floor types the default route must keep sending.
	FloorTypes []string `json:"floor_types"`
}

func orNone[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// splitPlatform separates the platform partition, which the route holds as the
// nil GUID in its project list, from the projects: the contract names it
// include_platform and never sends the nil GUID out.
func splitPlatform(ids []objectids.ProjectID) (projects []objectids.ProjectID, platform bool) {
	projects = make([]objectids.ProjectID, 0, len(ids))
	for _, id := range ids {
		if id.Valid() {
			projects = append(projects, id)
		} else {
			platform = true
		}
	}
	return projects, platform
}

func routeView(r notify.Route) RouteView {
	projects, platform := splitPlatform(r.ProjectIDs)
	v := RouteView{
		ID: r.ID, Name: r.Name, Enabled: r.Enabled, IsDefault: r.IsDefault,
		MinSeverity: string(r.MinSeverity), MinConfidence: string(r.MinConfidence),
		Categories: orNone(r.Categories), ProjectIDs: projects, IncludePlatform: platform,
		IncludeFloorTypes: r.IncludeFloorTypes, IncludeDerived: r.IncludeDerived,
		Recipients: RouteRecipients{
			Kind: string(r.Recipients.Kind), Roles: orNone(r.Recipients.Roles), UserIDs: orNone(r.Recipients.UserIDs),
		},
		Channels: make([]string, 0, len(r.Channels)), RateCapPerHour: r.RateCapPerHour, DigestHourUTC: r.DigestHour(),
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.Recipients.Permission != "" {
		p := r.Recipients.Permission
		v.Recipients.Permission = &p
	}
	for _, c := range r.Channels {
		v.Channels = append(v.Channels, string(c))
	}
	return v
}

// routeBody is the create and update body (v2.yaml SecuritySignalRouteWrite):
// the whole route but its id and whether it is the default.
type routeBody struct {
	Name              *string               `json:"name"`
	Enabled           *bool                 `json:"enabled"`
	MinSeverity       string                `json:"min_severity"`
	MinConfidence     string                `json:"min_confidence"`
	Categories        []string              `json:"categories"`
	ProjectIDs        []objectids.ProjectID `json:"project_ids"`
	IncludePlatform   bool                  `json:"include_platform"`
	IncludeFloorTypes bool                  `json:"include_floor_types"`
	IncludeDerived    bool                  `json:"include_derived"`
	Recipients        *RouteRecipients      `json:"recipients"`
	Channels          []string              `json:"channels"`
	RateCapPerHour    *int                  `json:"rate_cap_per_hour"`
	DigestHourUTC     *int                  `json:"digest_hour_utc"`
}

// route is the body as the store takes it; a missing required field is a
// 400 naming it.
func (b routeBody) route() (notify.Route, string) {
	switch {
	case b.Name == nil:
		return notify.Route{}, "name is required"
	case b.Enabled == nil:
		return notify.Route{}, "enabled is required"
	case b.Recipients == nil:
		return notify.Route{}, "recipients is required"
	}
	projects := orNone(b.ProjectIDs)
	if b.IncludePlatform {
		// The route holds the platform partition as the nil GUID in its list.
		projects = append(slices.Clone(projects), objectids.ProjectID{})
	}
	r := notify.Route{
		Name: strings.TrimSpace(*b.Name), Enabled: *b.Enabled,
		MinSeverity: securitysignal.Severity(b.MinSeverity), MinConfidence: securitysignal.Confidence(b.MinConfidence),
		Categories: orNone(b.Categories), ProjectIDs: projects,
		IncludeFloorTypes: b.IncludeFloorTypes, IncludeDerived: b.IncludeDerived,
		Recipients: notify.Recipients{
			Kind: notify.RecipientKind(b.Recipients.Kind), Roles: orNone(b.Recipients.Roles), UserIDs: orNone(b.Recipients.UserIDs),
		},
		RateCapPerHour: notify.DefaultRateCapPerHour, DigestHourUTC: b.DigestHourUTC,
	}
	if b.Recipients.Permission != nil {
		r.Recipients.Permission = *b.Recipients.Permission
	}
	if b.RateCapPerHour != nil {
		r.RateCapPerHour = *b.RateCapPerHour
	}
	for _, c := range b.Channels {
		r.Channels = append(r.Channels, notify.Channel(c))
	}
	return r, ""
}

// List answers every route, the default first.
func (h *RoutesHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	routes, err := h.service.List(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal routes list failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal notification routes")
		return
	}
	out := RouteList{Routes: make([]RouteView, 0, len(routes)), FloorTypes: orNone(securitysignal.FloorTypes(securitysignal.Builtin()))}
	showIDs := h.showsUserIDs(r)
	for _, route := range routes {
		out.Routes = append(out.Routes, readView(route, showIDs))
	}
	writeJSON(w, http.StatusOK, out)
}

// Get answers one route.
func (h *RoutesHandler) Get(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	id, ok := routeID(w, r)
	if !ok {
		return
	}
	route, err := h.service.Get(r.Context(), id)
	if err != nil {
		writeRouteError(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, readView(route, h.showsUserIDs(r)))
}

// Create writes a new route.
func (h *RoutesHandler) Create(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	author, ok := ruleAuthor(w, r)
	if !ok {
		return
	}
	in, ok := decodeRoute(w, r)
	if !ok {
		return
	}
	created, err := h.service.Create(r.Context(), in, author)
	if err != nil {
		writeRouteError(r.Context(), w, err)
		return
	}
	annotateRoute(r.Context(), "security_signal_route.created", created.ID, "created")
	writeJSON(w, http.StatusCreated, routeView(created))
}

// Update replaces one route.
func (h *RoutesHandler) Update(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	author, ok := ruleAuthor(w, r)
	if !ok {
		return
	}
	id, ok := routeID(w, r)
	if !ok {
		return
	}
	in, ok := decodeRoute(w, r)
	if !ok {
		return
	}
	in.ID = id
	updated, err := h.service.Update(r.Context(), in, author)
	if err != nil {
		writeRouteError(r.Context(), w, err)
		return
	}
	annotateRoute(r.Context(), "security_signal_route.updated", id, "updated")
	writeJSON(w, http.StatusOK, routeView(updated))
}

// Delete deletes one route; never the default.
func (h *RoutesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	author, ok := ruleAuthor(w, r)
	if !ok {
		return
	}
	id, ok := routeID(w, r)
	if !ok {
		return
	}
	if err := h.service.Delete(r.Context(), id, author); err != nil {
		writeRouteError(r.Context(), w, err)
		return
	}
	annotateRoute(r.Context(), "security_signal_route.deleted", id, "deleted")
	w.WriteHeader(http.StatusNoContent)
}

func (h *RoutesHandler) ready(w http.ResponseWriter) bool {
	if h == nil || h.service == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal notification routes are not available")
		return false
	}
	return true
}

func routeID(w http.ResponseWriter, r *http.Request) (objectids.ObjectID, bool) {
	id, ok := objectids.Param[objectids.ObjectID](chi.URLParam(r, "route_id"))
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, "security signal notification route not found")
	}
	return id, ok
}

func decodeRoute(w http.ResponseWriter, r *http.Request) (notify.Route, bool) {
	var body routeBody
	decoder := json.NewDecoder(io.LimitReader(r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return notify.Route{}, false
	}
	route, problem := body.route()
	if problem != "" {
		apierr.WriteStatus(w, http.StatusBadRequest, problem)
		return notify.Route{}, false
	}
	return route, true
}

func writeRouteError(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, notify.ErrRouteNotFound):
		apierr.WriteStatus(w, http.StatusNotFound, "security signal notification route not found")
	case errors.Is(err, notify.ErrInvalidRoute):
		apierr.WriteStatus(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, securitysignal.ErrFloorRoute), errors.Is(err, notify.ErrDefaultRoute):
		apierr.WriteStatus(w, http.StatusConflict, err.Error())
	default:
		slog.ErrorContext(ctx, "security signal route change failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not change the security signal notification route")
	}
}

// annotateRoute names the route and the change in the admin audit row of
// the request; never a recipient.
func annotateRoute(ctx context.Context, action string, id objectids.ObjectID, change string) {
	audit.Annotate(ctx, audit.Annotation{
		Action: action, EntityType: notify.RouteResource, EntityGUID: audit.GUID(id), EntityName: change,
	})
}
