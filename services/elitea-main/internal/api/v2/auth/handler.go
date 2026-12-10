package auth

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit/accessevent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type Handler struct {
	permissions     auth.PermissionResolver
	tokens          tokenRepository
	// recentAuthentication is the sign-in check of the token scope rule
	// (ADR-0059 R1.3a). The zero value is the deployment's limit.
	recentAuthentication apimw.RecentAuthentication
	// accessAudit appends the admin.access.changed event of a token scope
	// change, in the change's transaction.
	accessAudit securityaudit.Appender
}

type Option func(*Handler)

func WithPermissionResolver(resolver auth.PermissionResolver) Option {
	return func(handler *Handler) {
		handler.permissions = resolver
	}
}

func NewHandler(pool *pgxpool.Pool, opts ...Option) *Handler {
	handler := &Handler{accessAudit: accessevent.DefaultAppender(accessEventSource)}
	if pool != nil {
		handler.tokens = newPostgresTokenRepository(pool)
	}
	for _, opt := range opts {
		opt(handler)
	}
	return handler
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(noStore)
	r.Get("/permissions/prompt_lib/{projectID}", h.PermissionList)
	r.Get("/permissions/administration", h.AdministrationPermissionList)
	r.Get("/token/", h.TokenList)
	// Static, so it wins over the {tokenUUID} pattern below; a UUID is never
	// the word "admin_scopes".
	r.Get("/token/admin_scopes", h.TokenAdminScopeOffer)
	r.Get("/token/{tokenUUID}", h.TokenGet)
	r.Post("/token/", h.TokenCreate)
	r.Put("/token/{tokenUUID}/admin_scopes", h.TokenSetAdminScopes)
	r.Delete("/token/{tokenUUID}", h.TokenDelete)
	return r
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		next.ServeHTTP(w, r)
	})
}

type Permission struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

func (h *Handler) PermissionList(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		apierr.Write(w, apierr.Unauthorized("not authenticated"))
		return
	}

	projectID := chi.URLParam(r, "projectID")
	result := []Permission{}
	if h.permissions != nil {
		resolution, err := h.permissions.ResolvePermissions(
			r.Context(),
			user,
			auth.PermissionModeDefault,
			projectID,
		)
		if err == nil {
			result = make([]Permission, 0, len(resolution.Permissions))
			for _, p := range resolution.Permissions {
				result = append(result, Permission{Name: p, Enabled: true})
			}
		}
	}

	writeJSON(w, http.StatusOK, result)
}

// AdministrationPermissionList answers the caller's own administration-mode
// permissions, the set the admin SPA's boot gate reads (adminui.Handler's
// resolvePermissions). The user app shows its "Admin portal" link when the
// list is not empty.
//
// It is presentation only, like the admin SPA's injected list: every admin
// route resolves its permission again. A missing resolver, a refusal or a
// failure answers an empty list, never more than the caller holds.
func (h *Handler) AdministrationPermissionList(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		apierr.Write(w, apierr.Unauthorized("not authenticated"))
		return
	}

	result := []Permission{}
	if h.permissions != nil {
		resolution, err := h.permissions.ResolvePermissions(
			r.Context(),
			user,
			auth.PermissionModeAdministration,
			"",
		)
		if err == nil {
			result = make([]Permission, 0, len(resolution.Permissions))
			for _, p := range resolution.Permissions {
				result = append(result, Permission{Name: p, Enabled: true})
			}
		}
	}

	writeJSON(w, http.StatusOK, result)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
