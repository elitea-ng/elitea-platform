package middleware

// The project access refusals that become access.cross_tenant (ADR-0058
// E2.6b, #2656) and the bound project refusal that becomes
// access.authz_denied. Each hands a candidate to the request's sink and
// returns: no database read, no status, body, header or timing changes. The
// signal's consumer checks what the refusal could not know (does the
// project exist, is the caller a member) off the request path.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The reasons of access.cross_tenant (label reason).
const (
	// CrossTenantReasonNonMember: the project access gate refused a caller
	// who is not a member of the existing project the path names.
	CrossTenantReasonNonMember = "non_member"
	// CrossTenantReasonSelector: a project selector header named a project
	// the caller may not use; the request was served from the caller's own
	// project, as before.
	CrossTenantReasonSelector = "selector_not_entitled"
	// CrossTenantReasonBinding: a token bound to one project selected
	// another the caller is not a member of (HTTP 400
	// project_scope_conflict).
	CrossTenantReasonBinding = "binding_conflict"
	// CrossTenantReasonForeignEntity: the entity the request named belongs
	// to another project (HTTP 404, as for an entity that does not exist).
	CrossTenantReasonForeignEntity = "foreign_entity"
)

// AuthzReasonProjectInactive: the project a token is bound to is not
// available (HTTP 403 project_inactive): an own-project refusal.
const AuthzReasonProjectInactive = "project_inactive"

// emitCrossTenant hands one access.cross_tenant candidate to the sink.
func emitCrossTenant(r *http.Request, userID objectids.UserID, project objectids.ProjectID, check accesssignal.Check, reason string) {
	if accesssignal.SinkFrom(r.Context()) == nil || !userID.Valid() || !project.Valid() {
		return
	}
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind:      accesssignal.KindCrossTenant,
		ProjectID: project,
		UserGUID:  userID,
		Reason:    reason,
		Check:     check,
	}))
}

// SignalForeignEntity records that the entity a request named was not found
// in the project of the path, for a handler that answers 404: the consumer
// keeps the signal only when the entity exists in exactly one other project
// the caller is not a member of. entityID is a uuid. It reads nothing and
// never blocks.
func SignalForeignEntity(r *http.Request, pathProject objectids.ProjectID, kind, entityID string) {
	if r == nil || accesssignal.SinkFrom(r.Context()) == nil || !pathProject.Valid() {
		return
	}
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return
	}
	userID := callerUserID(user)
	if !userID.Valid() {
		return
	}
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind:       accesssignal.KindCrossTenant,
		ProjectID:  pathProject,
		UserGUID:   userID,
		Reason:     CrossTenantReasonForeignEntity,
		Check:      accesssignal.CheckEntityOwner,
		EntityKind: kind,
		EntityID:   entityID,
	}))
}

// emitProjectInactive records the bound project refusal as an own-project
// access.authz_denied in the bound project.
func emitProjectInactive(r *http.Request, user auth.User, boundID objectids.ProjectID) {
	if accesssignal.SinkFrom(r.Context()) == nil {
		return
	}
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind:      accesssignal.KindAuthzDenied,
		ProjectID: boundID,
		UserGUID:  callerUserID(user),
		Code:      AuthzReasonProjectInactive,
	}))
}
