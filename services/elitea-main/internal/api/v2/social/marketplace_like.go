package social

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// Likes on the Marketplace (#3358).
//
// The Marketplace keeps every listing's likes in the PUBLIC project's
// social_likes, keyed by the listing's public twin (an `application` row for an
// agent, a `skill` row for a skill). The like routes sit behind the project
// membership gate, and the people who browse the Marketplace are, as a rule,
// not members of the public project, so every like they made was refused.
//
// The owner's rule (2026-12-09): in the public project ONLY, any signed-in
// user whose account is not suspended may like or unlike an item that is
// listed on the Marketplace. Nothing else in the public project opens up:
// every other social route, every other entity of the public project, and
// every like route of every other project keep the membership gate.
//
// "Listed" is the Marketplace's own visibility rule (internal/marketplace
// marketplace.VisibleListingPredicate, shared with the search): a `listed`
// listing with at least one live version, whose twin is the entity the route
// names. A like of a delisted or withdrawn listing, or of an id that is not a
// listing twin, falls through to the membership gate. An unlike only needs the
// twin, so a like can always be taken back.
//
// The membership gate is not consulted first, although a member would pass
// it: a refusal there records a cross-tenant access signal, and every
// Marketplace like by a non-member would then raise one. The admission is one
// indexed read, and only like routes of the public project pay it.

// marketplaceLikeKinds maps the like route's entity type to the listing kind
// whose twin it is. Agents are liked as `application`, skills as `skill`.
var marketplaceLikeKinds = map[string]string{"application": "agent", "skill": "skill"}

// marketplaceLikeAdmission is true when the user may like or unlike the
// listing twin in the public project without being a member of it: the
// account exists and is not suspended, the public project is not suspended,
// and the entity is the twin of a listing of the matching kind. A like ($5
// true) also needs the listing to be one the Marketplace shows
// (marketplace.VisibleListingPredicate, the search's own rule). An unlike
// does not, so a like made while the listing was shown can still be taken
// back after it is delisted or its versions are withdrawn; an unlike only
// ever removes the caller's own row. A NULL suspension flag refuses, as in
// projectaccess.Membership.
var marketplaceLikeAdmission = `SELECT
    EXISTS (SELECT 1 FROM auth_core__user WHERE id = $2 AND suspended IS FALSE)
    AND NOT EXISTS (SELECT 1 FROM centry.project WHERE id = $1 AND suspended IS NOT FALSE)
    AND EXISTS (
        SELECT 1 FROM elitea_marketplace.listings l
        WHERE l.kind = $3 AND l.entity_id = $4
          AND (NOT $5::boolean OR (` + marketplace.VisibleListingPredicate("l") + `)))`

// requireLikeAccess admits a like or unlike of a listed Marketplace item in
// the public project for any signed-in, non-suspended user, and hands every
// other request to the membership gate unchanged.
func (h *Handler) requireLikeAccess(membership func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		gated := membership(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.admitsMarketplaceLike(r) {
				next.ServeHTTP(w, r)
				return
			}
			gated.ServeHTTP(w, r)
		})
	}
}

// admitsMarketplaceLike reports whether the request is a like route of the
// public project naming a listed Marketplace twin, from a user the rule
// admits. Any doubt (no pool, a malformed id, a failed query) answers false,
// and the membership gate decides.
func (h *Handler) admitsMarketplaceLike(r *http.Request) bool {
	if h.pool == nil {
		return false
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok || projectID != publicproject.ID() {
		return false
	}
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user.ID == "" {
		return false
	}
	userID, err := strconv.ParseInt(user.ID, 10, 64)
	if err != nil || userID <= 0 {
		return false
	}
	entityType, entityID := likeTarget(r)
	kind, ok := marketplaceLikeKinds[entityType]
	if !ok {
		return false
	}
	id, err := strconv.ParseInt(entityID, 10, 64)
	if err != nil || id <= 0 {
		return false
	}
	var admitted bool
	liking := r.Method != http.MethodDelete
	if err := h.pool.QueryRow(r.Context(), marketplaceLikeAdmission, projectID, userID, kind, id, liking).Scan(&admitted); err != nil {
		slog.WarnContext(r.Context(), "social: marketplace like admission failed", "err", err)
		return false
	}
	return admitted
}

// likeTarget is the entity a like route names. The older route form
// `/application/{applicationID}` carries no entity type.
func likeTarget(r *http.Request) (entityType, entityID string) {
	entityType = chi.URLParam(r, "entityType")
	entityID = chi.URLParam(r, "entityID")
	if entityType == "" {
		entityType = "application"
	}
	if entityID == "" {
		entityID = chi.URLParam(r, "applicationID")
	}
	return entityType, entityID
}
