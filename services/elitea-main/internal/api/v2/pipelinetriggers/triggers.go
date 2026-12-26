package pipelinetriggers

// The helpers that the webhook routes and the schedule routes share: the path
// segments, the caller, the audit annotation. The routes of the old per-version
// trigger (read, reveal, create or rotate, revoke) were removed with the
// address of the old trigger (ADR-0069, issue 4561); nothing creates or reads a
// row of `pipeline_triggers` any more.

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The two entry points, named in the conversation and in the audit row.
const (
	OriginWebhook  = "Webhook"
	OriginSchedule = "Schedule"
)

// routeTarget resolves and validates the two path segments every settings route
// carries. It answers the refusal itself and reports whether the caller may
// continue.
func (h *Handler) routeTarget(w http.ResponseWriter, r *http.Request) (string, objectids.ProjectID, objectids.ApplicationVersionID, bool) {
	var none objectids.ProjectID
	var noVersion objectids.ApplicationVersionID
	if h.pool == nil {
		writeError(w, http.StatusServiceUnavailable, "triggers are not available on this deployment")
		return "", none, noVersion, false
	}
	// A number, other text or the nil GUID is answered like a GUID nobody has.
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return "", none, noVersion, false
	}
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return "", none, noVersion, false
	}
	versionID, ok := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return "", none, noVersion, false
	}
	return schema, projectID, versionID, true
}

// actorID is the authenticated caller's user id.
//
// It is taken from the CONTEXT the Auth middleware wrote and never from the
// body. `created_by` and `author_id` decide what an unattended run may do, so a
// caller-supplied value there would be self-service impersonation.
func (h *Handler) actorID(w http.ResponseWriter, r *http.Request) (objectids.UserID, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication is required")
		return objectids.UserID{}, false
	}
	actorID, ok := user.OwningUserID()
	if !ok {
		writeError(w, http.StatusUnauthorized, "this caller has no user identity")
		return objectids.UserID{}, false
	}
	return actorID, true
}

// annotate gives the audit middleware the domain meaning of a settings write.
// Without it the row still exists and still names the route; with it the row
// names the pipeline or the agent.
//
// The entity type is the trigger's KIND. It was always "pipeline", so the
// trail listed a change to an agent's webhook credential as a pipeline
// change.
func (h *Handler) annotate(r *http.Request, kind string, versionID objectids.ApplicationVersionID, name string, projectID objectids.ProjectID) {
	audit.Annotate(r.Context(), audit.Annotation{
		EntityType: auditEntityType(kind),
		EntityName: name,
		EntityGUID: audit.GUID(versionID),
		ProjectID:  &projectID,
	})
}

// auditEntityType is the audit entity type for a trigger kind. An unknown or
// empty kind is a pipeline, which is what every row before 0142 was issued
// for. A `workspace_thread` trigger (0159) is recorded as a pipeline too:
// the audit entity is the version that anchors the trigger.
func auditEntityType(kind string) string {
	if kind == TargetKindAgent {
		return TargetKindAgent
	}
	return TargetKindPipeline
}
