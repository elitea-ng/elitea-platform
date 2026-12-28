// Package adminaccess serves the console capability document (ADR-0059
// decision 6, story R3.1a):
//
//	GET /api/v2/console/capabilities
//	GET /api/v2/console/capabilities/items/{item_id}
//
// The first answers, for the caller, the areas and items of the console they
// can open, each at `read` or `write`, their administration roles and their
// active elevation. It is computed from the item table and the permission
// table of internal/adminaccess and from the caller's administration set,
// resolved by the same resolver call the route gates make
// (middleware.RequireCentralPermissions). It carries no permission name: the
// console must not rebuild gate logic from one.
//
// The second answers, for one item, its label key and the roles that grant
// it, by role name. It names no person: any signed-in user may read it, and
// the access-denied page reads it for an item the caller cannot open.
//
// Neither route is gated. A caller with no administration permission gets
// 200 with no area, so the console can tell "no access" from "failed". The
// document is a statement of what the server will answer, never an
// enforcement: every route the console opens resolves its own gate.
package adminaccess

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The routes, relative to the /api/v2/console group.
const (
	ConsolePath = "/capabilities"
	ItemPath    = "/capabilities/items/{item_id}"
)

// Role is an administration role, by name.
type Role struct {
	Name string
	// BuiltIn is true when the deployment records the role as built-in
	// (elitea_auth.admin_role_seeds), not because of its name.
	BuiltIn bool
	// Marker is the seed row's marker, empty for a custom role.
	Marker string
}

// GrantingRole is a role that holds at least one of an item's permissions,
// with the ones it holds.
type GrantingRole struct {
	Role
	Permissions []string
}

// RoleReader reads administration roles. *PostgresRoles is the production one.
type RoleReader interface {
	// HeldRoles are the administration roles the user holds.
	HeldRoles(ctx context.Context, userID objectids.UserID) ([]Role, error)
	// GrantingRoles are the administration roles that hold any of names.
	GrantingRoles(ctx context.Context, names []string) ([]GrantingRole, error)
}

// Elevation is the caller's active elevation (ADR-0059 decision 5).
type Elevation struct {
	ID        string
	Level     string
	ExpiresAt time.Time
}

// ElevationReader reads the active elevation of one person bound to ONE
// browser session at `now`; nil, nil when there is none. An elevation is
// bound to the session that asked for it (decision 5, "Bound to one
// session"), so another session of the same person reads none.
// *PostgresElevationReader reads the ledger of R2.1 (story R3.10a, issue
// 2541).
type ElevationReader interface {
	ActiveElevation(ctx context.Context, userID objectids.UserID, sessionRef int64, now time.Time) (*Elevation, error)
}

// NoElevation is the ElevationReader of a composition without a database: no
// caller has an active elevation.
type NoElevation struct{}

// ActiveElevation answers none.
func (NoElevation) ActiveElevation(context.Context, objectids.UserID, int64, time.Time) (*Elevation, error) {
	return nil, nil
}

// Handler serves the two routes.
type Handler struct {
	resolver   auth.PermissionResolver
	roles      RoleReader
	elevations ElevationReader
	now        func() time.Time
	assistant  func(context.Context, auth.User) bool
}

// WithAssistantAvailability sets the function that says whether the console
// assistant is available to a caller: the assistant's own admission. Without
// it the document says false.
func (h *Handler) WithAssistantAvailability(available func(context.Context, auth.User) bool) *Handler {
	h.assistant = available
	return h
}

// NewHandler returns the handler. A nil resolver or role reader answers 503;
// a nil elevation reader is NoElevation.
func NewHandler(resolver auth.PermissionResolver, roles RoleReader, elevations ElevationReader) *Handler {
	if elevations == nil {
		elevations = NoElevation{}
	}
	return &Handler{resolver: resolver, roles: roles, elevations: elevations, now: time.Now}
}

// WithClock reads the time from now: the elevation's activity and the
// document's server time. Tests pin it.
func (h *Handler) WithClock(now func() time.Time) *Handler {
	if now != nil {
		h.now = now
	}
	return h
}

// Register mounts the routes on the /api/v2/console router, behind
// middlewares.
func (h *Handler) Register(r chi.Router, middlewares ...func(http.Handler) http.Handler) {
	r.With(middlewares...).Get(ConsolePath, h.Console)
	r.With(middlewares...).Get(ItemPath, h.Item)
}

/* ── the wire shapes (v2.yaml AdminConsoleDocument, AdminConsoleItem) ──── */

type documentBody struct {
	Areas []areaBody `json:"areas"`
	// Actions are the ids of the console actions the caller holds
	// (adminaccess.ConsoleActions), sorted: the controls narrower than their
	// item (R4.9, issue 2623).
	Actions   []string       `json:"actions"`
	Roles     []roleBody     `json:"roles"`
	Elevation *elevationBody `json:"elevation"`
	// AssistantAvailable is true when the caller's browser session could open
	// the console assistant now but for the age of its sign-in. It is decided
	// by the assistant's own admission (adminassistant.Handler.Available), not
	// by a copy of its rules; a failure to decide is false.
	AssistantAvailable bool `json:"assistant_available"`
}

type areaBody struct {
	ID       string     `json:"id"`
	LabelKey string     `json:"label_key"`
	Items    []itemBody `json:"items"`
}

type itemBody struct {
	ID       string `json:"id"`
	LabelKey string `json:"label_key"`
	Level    string `json:"level"`
}

type roleBody struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	BuiltIn     bool   `json:"built_in"`
}

type elevationBody struct {
	ID        string    `json:"id"`
	Level     string    `json:"level"`
	ExpiresAt time.Time `json:"expires_at"`
	// ServerTime is the server's clock when the document was written: the
	// console counts down from ExpiresAt against it, not against the
	// browser's clock alone (R3.10b, issue 2617).
	ServerTime time.Time `json:"server_time"`
}

type itemDetailBody struct {
	ID            string             `json:"id"`
	Area          string             `json:"area"`
	LabelKey      string             `json:"label_key"`
	AreaLabelKey  string             `json:"area_label_key"`
	Available     bool               `json:"available"`
	GrantingRoles []grantingRoleBody `json:"granting_roles"`
}

type grantingRoleBody struct {
	roleBody
	Level string `json:"level"`
}

// roleOrder puts the built-in roles first, in console order, then the
// custom roles by name.
func roleOrder(a, b Role) int {
	rank := func(r Role) int {
		if r.BuiltIn {
			for i, declared := range registry.BuiltInRoles() {
				if declared.Name == r.Name {
					return i
				}
			}
		}
		return len(registry.BuiltInRoles())
	}
	if d := rank(a) - rank(b); d != 0 {
		return d
	}
	return strings.Compare(a.Name, b.Name)
}

func role(r Role) roleBody {
	body := roleBody{Name: r.Name, BuiltIn: r.BuiltIn}
	if r.BuiltIn {
		if declared, ok := registry.LookupBuiltInRole(r.Name); ok {
			body.DisplayName = declared.DisplayName
		}
	}
	return body
}

/* ── GET /console/capabilities ────────────────────────────────────────────────── */

// Console answers the capability document of the caller.
func (h *Handler) Console(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "authentication required")
		return
	}
	document, err := h.Document(r.Context(), user)
	var failure *DocumentError
	switch {
	case errors.As(err, &failure) && failure.Unconfigured:
		apierr.WriteStatus(w, http.StatusServiceUnavailable, failure.Message)
	case err != nil:
		message := "the console document could not be read"
		if failure != nil {
			message = failure.Message
		}
		h.fail(w, r, message, err)
	default:
		writeJSON(w, document)
	}
}

// Document is the capability document of one caller: the body Console writes.
// The administration step runner's `capabilities` tool answers this function's
// result and no copy of it, so the two cannot differ for the same caller
// (ADR-0064 decision 3). The error is a *DocumentError.
func (h *Handler) Document(ctx context.Context, user auth.User) (Document, error) {
	if h.resolver == nil || h.roles == nil {
		return Document{}, &DocumentError{Message: "the console capability document is not configured", Unconfigured: true}
	}
	body := Document{Areas: []areaBody{}, Actions: []string{}, Roles: []roleBody{}}
	// No administration route gate admits a native device session
	// (ADR-0059 decision 7), and the gates refuse it before resolving
	// anything: so does the document, with no role and no elevation, since
	// a session that opens nothing acts with none.
	if apimw.AdministrationGatesRefuse(user) {
		return body, nil
	}
	// The call the route gates make: the caller's principal, credential
	// included, in the administration mode, with no project.
	resolution, err := h.resolver.ResolvePermissions(ctx, user, auth.PermissionModeAdministration, "")
	if errors.Is(err, auth.ErrPermissionDenied) {
		// A refused principal holds no administration permission: an
		// answer, not a failure.
		return body, nil
	}
	if err != nil {
		return Document{}, &DocumentError{Message: "permission resolution failed", Cause: err}
	}
	held := registry.SetOf(resolution.Permissions...)
	for _, area := range registry.ConsoleAccess(held) {
		out := areaBody{ID: string(area.Area), LabelKey: registry.AreaLabelKey(area.Area), Items: []itemBody{}}
		for _, access := range area.Items {
			out.Items = append(out.Items, itemBody{
				ID: access.Item.ID, LabelKey: access.Item.LabelKey(), Level: string(access.Level),
			})
		}
		body.Areas = append(body.Areas, out)
	}
	// A sealed session cannot call the elevation routes, so the document
	// does not offer their actions (the console then polls none of them).
	body.Actions = registry.ConsoleActionsHeldBy(held, user.Credential().IsSealed())
	if resolution.UserID.Valid() {
		// The roles are the ones the resolution acted with
		// (PermissionResolution.Roles), from the same query as the areas: a
		// personal access token that acts with none lists none, not its
		// owner's. The role reader only adds the built-in flag.
		roles, err := h.roles.HeldRoles(ctx, resolution.UserID)
		if err != nil {
			return Document{}, &DocumentError{Message: "the roles could not be read", Cause: err}
		}
		roles = slices.DeleteFunc(roles, func(held Role) bool { return !slices.Contains(resolution.Roles, held.Name) })
		slices.SortFunc(roles, roleOrder)
		for _, held := range roles {
			body.Roles = append(body.Roles, role(held))
		}
		// The elevation of THIS session only: the resolution's session
		// reference, which is 0 for a credential that can hold none (a
		// token, a native session) and then reads none. It is the same
		// reference the resolver grants an elevation's permissions by
		// (legacyrbac elevationGrants), so a session that resolves to 0
		// holds no elevated permission either: the document and the access
		// agree. A request and a start refuse a session reference of 0
		// (ElevationRequest, ElevationStart), so no such session has one.
		if resolution.ElevationSessionRef > 0 {
			now := h.now().UTC()
			elevation, err := h.elevations.ActiveElevation(ctx, resolution.UserID, resolution.ElevationSessionRef, now)
			if err != nil {
				return Document{}, &DocumentError{Message: "the elevation could not be read", Cause: err}
			}
			if elevation != nil {
				body.Elevation = &elevationBody{
					ID: elevation.ID, Level: elevation.Level, ExpiresAt: elevation.ExpiresAt.UTC(), ServerTime: now,
				}
			}
		}
	}
	if h.assistant != nil {
		body.AssistantAvailable = h.assistant(ctx, user)
	}
	return body, nil
}

// Document is the wire shape of the capability document (v2.yaml
// AdminConsoleDocument).
type Document = documentBody

// DocumentError is a failure to build the document. Unconfigured is true when
// the handler has no resolver or role reader.
type DocumentError struct {
	Message      string
	Cause        error
	Unconfigured bool
}

func (e *DocumentError) Error() string {
	if e.Cause == nil {
		return e.Message
	}
	return e.Message + ": " + e.Cause.Error()
}

func (e *DocumentError) Unwrap() error { return e.Cause }

/* ── GET /console/capabilities/items/{item_id} ────────────────────────────────── */

// Item answers one item and the roles that grant it.
func (h *Handler) Item(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.UserFromContext(r.Context()); !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "authentication required")
		return
	}
	item, ok := registry.LookupConsoleItem(chi.URLParam(r, "item_id"))
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, "no such console item")
		return
	}
	if h.roles == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the console capability document is not configured")
		return
	}
	granting, err := h.roles.GrantingRoles(r.Context(), item.Permissions)
	if err != nil {
		h.fail(w, r, "the roles could not be read", err)
		return
	}
	body := itemDetailBody{
		ID: item.ID, Area: string(item.Area), LabelKey: item.LabelKey(),
		AreaLabelKey: registry.AreaLabelKey(item.Area), Available: item.Available,
		GrantingRoles: []grantingRoleBody{},
	}
	slices.SortFunc(granting, func(a, b GrantingRole) int { return roleOrder(a.Role, b.Role) })
	for _, grant := range granting {
		// A role that is never assigned opens nothing for anybody.
		if grant.Marker == string(registry.MarkerUnassignable) {
			continue
		}
		level, open := item.Level(registry.SetOf(grant.Permissions...))
		if !open {
			continue
		}
		body.GrantingRoles = append(body.GrantingRoles, grantingRoleBody{roleBody: role(grant.Role), Level: string(level)})
	}
	writeJSON(w, body)
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, message string, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled) {
		return
	}
	slog.ErrorContext(r.Context(), "console: "+message, "error", err, "path", r.URL.Path)
	apierr.WriteStatus(w, http.StatusInternalServerError, message)
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	// The document changes with the caller's roles; a cached copy would
	// leave controls that will be refused.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}
