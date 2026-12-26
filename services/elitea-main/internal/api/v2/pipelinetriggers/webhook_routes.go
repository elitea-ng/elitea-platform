package pipelinetriggers

// The webhook routes (ADR-0069, issue 4552). They are session-authenticated
// and project-gated in the router, beside the settings routes of the legacy
// trigger. The sender's route is webhook_inbound.go.
//
//	GET    /projects/{projectID}/inbound_webhooks                                  list of the project
//	GET    /projects/{projectID}/application_versions/{versionID}/inbound_webhooks list of one version
//	POST   /projects/{projectID}/application_versions/{versionID}/inbound_webhooks create
//	GET    /projects/{projectID}/inbound_webhooks/{webhookID}                      read
//	PATCH  /projects/{projectID}/inbound_webhooks/{webhookID}                      change
//	DELETE /projects/{projectID}/inbound_webhooks/{webhookID}                      revoke
//	POST   /projects/{projectID}/inbound_webhooks/{webhookID}:pause
//	POST   /projects/{projectID}/inbound_webhooks/{webhookID}:resume
//	POST   /projects/{projectID}/inbound_webhooks/{webhookID}:move_to_version
//	POST   /projects/{projectID}/inbound_webhooks/{webhookID}:rotate              (webhook_rotate.go)
//	POST   /projects/{projectID}/inbound_webhooks/{webhookID}:regenerate          (webhook_rotate.go)
//
// WHO MAY DO WHAT. The router gates the reads on the version's read
// permission and every write on its update permission, as for the legacy
// trigger. A write also needs the right to run the agent (a webhook runs with
// its owner's authority), and it must be the owner who writes: the owner of a
// webhook is the member who made it, and only they change it. A change of
// owner and the rights of an administrator are separate stories (ADR-0069
// decisions 7a and 12) and are not here. A member sees the webhooks of a
// project that are their own, in both lists and on a single read.
//
// WHAT IS NOT HERE. The version of a webhook changes only through
// move_to_version. The mode, the provider and the owner never change: a
// webhook of another mode is a new webhook.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The actions a webhook route writes into its audit row.
const (
	webhookActionCreate     = "inbound_webhook.create"
	webhookActionChange     = "inbound_webhook.change"
	webhookActionPause      = "inbound_webhook.pause"
	webhookActionResume     = "inbound_webhook.resume"
	webhookActionRotate     = "inbound_webhook.rotate"
	webhookActionRegenerate = "inbound_webhook.regenerate"
	webhookActionMove       = "inbound_webhook.move"
	webhookActionRevoke     = "inbound_webhook.revoke"
)

// annotateWebhook adds to the audit row of a webhook route what the route
// pattern cannot say: the action, and the id of the webhook in the entity
// name (the pattern carries no id, and the name of a webhook can change). The
// entity stays the version the webhook runs, as the entries of the trigger
// and schedule routes have it; those routes keep using annotate.
func (h *Handler) annotateWebhook(r *http.Request, action string, hook webhookRow, projectID objectids.ProjectID) {
	audit.Annotate(r.Context(), audit.Annotation{
		Action:     action,
		EntityType: auditEntityType(hook.TargetKind),
		EntityGUID: audit.GUID(hook.VersionID),
		EntityName: hook.ID.String(),
		ProjectID:  &projectID,
	})
}

// webhookRoute is the project of a route and its schema.
type webhookRoute struct {
	schema    string
	projectID objectids.ProjectID
}

// routeProject reads the project of the path. It answers the refusal itself.
func (h *Handler) routeProject(w http.ResponseWriter, r *http.Request) (webhookRoute, bool) {
	if h.pool == nil {
		writeError(w, http.StatusServiceUnavailable, "webhooks are not available on this deployment")
		return webhookRoute{}, false
	}
	// A number, other text or the nil GUID is answered like a GUID nobody has.
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return webhookRoute{}, false
	}
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return webhookRoute{}, false
	}
	return webhookRoute{schema: schema, projectID: projectID}, true
}

// routeVersion reads the version of the path.
func routeVersion(w http.ResponseWriter, r *http.Request) (objectids.ApplicationVersionID, bool) {
	versionID, ok := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return objectids.ApplicationVersionID{}, false
	}
	return versionID, true
}

// loadWebhook reads the webhook of the path. A malformed id, an id with no
// directory row, an id of another project and a missing row are all the same
// 404: a member of one project learns nothing about the webhooks of another.
func (h *Handler) loadWebhook(w http.ResponseWriter, r *http.Request) (webhookRoute, webhookRow, bool) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return route, webhookRow{}, false
	}
	id, valid := parseWebhookID(webhookParam(r))
	if !valid {
		writeError(w, http.StatusNotFound, "no such webhook in this project")
		return route, webhookRow{}, false
	}
	hook, err := h.webhookForRoute(r.Context(), route.schema, route.projectID, id)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "no such webhook in this project")
		return route, webhookRow{}, false
	case err != nil:
		h.log().Error("pipelinetriggers: read a webhook", "err", err)
		writeError(w, http.StatusInternalServerError, "the webhook could not be read")
		return route, webhookRow{}, false
	}
	return route, hook, true
}

// writer is the caller of a write: it must hold the run permission in the
// project, because a webhook runs with the authority of its owner and the
// owner is the caller. It answers the refusal itself.
func (h *Handler) writer(w http.ResponseWriter, r *http.Request, route webhookRoute) (objectids.UserID, bool) {
	actorID, ok := h.actorID(w, r)
	if !ok {
		return objectids.UserID{}, false
	}
	allowed, err := HoldsRunPermission(r.Context(), h.permissions, route.projectID, actorID)
	if err != nil {
		h.log().Error("pipelinetriggers: the run permission of a caller could not be read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the permission could not be checked")
		return objectids.UserID{}, false
	}
	if !allowed {
		writeCodedError(w, http.StatusForbidden, codeRunPermissionRequired,
			"you may not make or change a webhook for this version because you cannot run it")
		return objectids.UserID{}, false
	}
	return actorID, true
}

// ownerWriter is writer for a change of an existing webhook: the caller must
// also be its owner.
func (h *Handler) ownerWriter(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow,
) (objectids.UserID, bool) {
	actorID, ok := h.writer(w, r, route)
	if !ok {
		return objectids.UserID{}, false
	}
	if hook.OwnerID != actorID {
		writeCodedError(w, http.StatusForbidden, codeNotOwner, "only the owner of a webhook may change it")
		return objectids.UserID{}, false
	}
	return actorID, true
}

// writeWebhook answers 200 with the webhook.
func (h *Handler) writeWebhook(w http.ResponseWriter, r *http.Request, status int, hook webhookRow) {
	writeJSON(w, status, h.webhookViewOf(r.Context(), hook, time.Now()))
}

// failWebhookWrite answers the error of a write. It reports whether the
// request is finished (always true for a non-nil error).
func (h *Handler) failWebhookWrite(w http.ResponseWriter, err error, what string) bool {
	var state errWebhookState
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "no such webhook in this project")
	case errors.Is(err, ErrWebhookNameTaken):
		writeCodedError(w, http.StatusConflict, codeNameTaken, "a webhook of this version already has this name")
	case errors.As(err, &state) && state.state == webhookStateRevoked:
		writeCodedError(w, http.StatusConflict, codeRevoked, "the webhook is revoked and cannot be changed")
	case errors.As(err, &state):
		writeCodedError(w, http.StatusConflict, codeStateConflict,
			"the webhook is "+state.state+", which does not allow this change")
	default:
		h.log().Error("pipelinetriggers: "+what, "err", err)
		writeError(w, http.StatusInternalServerError, "the webhook could not be saved")
	}
	return true
}

// ListProjectWebhooks lists the webhooks of the caller in a project.
func (h *Handler) ListProjectWebhooks(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	filter, ok := h.listFilter(w, r, route)
	if !ok {
		return
	}
	h.writeWebhookList(w, r, route, objectids.ApplicationVersionID{}, filter, false)
}

// ListVersionWebhooks lists the webhooks of one version.
func (h *Handler) ListVersionWebhooks(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	versionID, ok := routeVersion(w, r)
	if !ok {
		return
	}
	filter, ok := h.listFilter(w, r, route)
	if !ok {
		return
	}
	_, err := h.resolveRunTarget(r.Context(), route.schema, versionID, pipelinesAndAgents)
	switch {
	case errors.Is(err, ErrVersionNotRunnable) || (err != nil && undefinedSchemaOrTable(err)):
		writeError(w, http.StatusNotFound, "no such pipeline or agent version in this project")
		return
	case err != nil:
		h.log().Error("pipelinetriggers: resolve version", "err", err)
		writeError(w, http.StatusInternalServerError, "the version could not be read")
		return
	}
	h.writeWebhookList(w, r, route, versionID, filter, true)
}

func (h *Handler) writeWebhookList(
	w http.ResponseWriter, r *http.Request, route webhookRoute, versionID objectids.ApplicationVersionID, filter webhookFilter, mayIncludeRevoked bool,
) {
	// Only the version list declares include_revoked; the project list never
	// shows a revoked webhook, as its contract says.
	includeRevoked := mayIncludeRevoked && r.URL.Query().Get("include_revoked") == "true"
	hooks, truncated, err := h.listWebhooks(r.Context(), route.schema, versionID, filter, includeRevoked)
	if err != nil {
		h.log().Error("pipelinetriggers: list webhooks", "err", err)
		writeError(w, http.StatusInternalServerError, "the webhooks could not be read")
		return
	}
	now := time.Now()
	items := make([]webhookView, 0, len(hooks))
	for _, hook := range hooks {
		items = append(items, h.webhookViewOf(r.Context(), hook, now))
	}
	// The caller was read by the filter of the list, so this read cannot fail.
	caller, _ := h.actorID(w, r)
	h.addListExtras(r.Context(), route, caller, hooks, items)
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "truncated": truncated})
}

// GetWebhook reads one webhook.
func (h *Handler) GetWebhook(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	// A member reads their own webhooks, and the ones that wait for them, as
	// in the lists; a holder of ManagePermission reads every one. The address
	// is half of the credential.
	if _, ok := h.seesWebhook(w, r, route, hook); !ok {
		return
	}
	h.writeWebhook(w, r, http.StatusOK, hook)
}

// CreateWebhook makes a webhook of a version, owned by the caller, and shows
// its secret once.
func (h *Handler) CreateWebhook(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	versionID, ok := routeVersion(w, r)
	if !ok {
		return
	}
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	actorID, ok := h.writer(w, r, route)
	if !ok {
		return
	}
	raw, err := readSettingsBody(r)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return
	}
	input, _, ok := h.parseWebhookCreate(w, r, route, versionID, raw)
	if !ok {
		return
	}
	if h.connectionsRefused(w, r, route.projectID, versionID, actorID) {
		return
	}
	input.OwnerID, input.CreatedBy = actorID, actorID
	created, err := h.createWebhook(r.Context(), input)
	switch {
	case errors.Is(err, errNoWebhookVault):
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	case h.failWebhookWrite(w, err, "create a webhook"):
		return
	}
	h.annotateWebhook(r, webhookActionCreate, created.Row, route.projectID)
	view := h.webhookViewOf(r.Context(), created.Row, time.Now())
	writeJSON(w, http.StatusCreated, withWebhookSecret(view, created.Secret))
}

// parseWebhookCreate reads the body of a create and resolves the version. It
// answers the refusal itself.
func (h *Handler) parseWebhookCreate(
	w http.ResponseWriter, r *http.Request, route webhookRoute, versionID objectids.ApplicationVersionID, raw []byte,
) (webhookInput, runTarget, bool) {
	body, err := parseCreateWebhookBody(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`name` is required (at most 128 characters) and `description` may have at most 2000 characters")
		return webhookInput{}, runTarget{}, false
	}
	mode, _, err := parseAuthMode(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"this webhook type is not supported; use `github`, `gitlab` (optionally with `auth_mode: standard_webhooks_hmac`), "+
				"or `auth_mode: hmac_sha256` with the header the sender signs into")
		return webhookInput{}, runTarget{}, false
	}
	if _, ok := h.checkSuppliedSecret(w, webhookRow{AuthMode: mode.AuthMode, Provider: mode.Provider},
		secretChange{Supplied: body.Secret}); !ok {
		return webhookInput{}, runTarget{}, false
	}
	requested, err := parseTriggerControls(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` must be a non-empty list of provider event names, or [\"*\"] for every event, "+
				"and `allow_variable_overrides` must be true or false")
		return webhookInput{}, runTarget{}, false
	}
	onApproval, err := parseOnApprovalRequired(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, onApprovalRequiredMessage)
		return webhookInput{}, runTarget{}, false
	}
	target, err := h.resolveRunTarget(r.Context(), route.schema, versionID, pipelinesAndAgents)
	switch {
	case errors.Is(err, ErrVersionNotRunnable):
		writeError(w, http.StatusNotFound, "no such pipeline or agent version in this project")
		return webhookInput{}, runTarget{}, false
	case err != nil:
		h.log().Error("pipelinetriggers: resolve version", "err", err)
		writeError(w, http.StatusInternalServerError, "the version could not be read")
		return webhookInput{}, runTarget{}, false
	}
	kind := targetKindOf(target)
	if body.TargetKind != "" && body.TargetKind != kind {
		writeError(w, http.StatusBadRequest, "`target_kind` must be `"+kind+"`, the kind of this version")
		return webhookInput{}, runTarget{}, false
	}
	controls, err := resolveControlsForKind(requested, mode, true, triggerRow{}, false, kind)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` filters a GitHub or GitLab webhook only: a custom sender names no provider event")
		return webhookInput{}, runTarget{}, false
	}
	return webhookInput{
		ProjectID:              route.projectID,
		ApplicationID:          target.ApplicationID,
		VersionID:              versionID,
		Name:                   body.Name,
		Description:            body.Description,
		TargetKind:             kind,
		Mode:                   mode,
		Secret:                 body.Secret,
		EventFilter:            controls.EventFilter,
		AllowVariableOverrides: controls.AllowVariableOverrides,
		OnApprovalRequired:     onApproval,
	}, target, true
}

// PatchWebhook changes the name, the description, the event filter, the
// variable opt-in and the approval setting of a webhook of the caller.
func (h *Handler) PatchWebhook(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.ownerOrManager(w, r, route, hook)
	if !ok {
		return
	}
	raw, err := readSettingsBody(r)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return
	}
	// An administrator who is not the owner sets limits and nothing else.
	if !caller.isOwner(hook) && !bodyNamesLimitsOnly(raw) {
		writeCodedError(w, http.StatusForbidden, codeNotOwner,
			"only the owner of a webhook may change more than its limits")
		return
	}
	changes, ok := h.parseWebhookChanges(w, r, hook, raw, caller.Manages)
	if !ok {
		return
	}
	id := hook.ID
	changed, err := h.changeWebhook(r.Context(), route.schema, id, changes)
	if h.failWebhookWrite(w, err, "change a webhook") {
		return
	}
	h.annotateWebhook(r, webhookActionChange, changed, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, changed)
}

// parseWebhookChanges reads a change. It answers the refusal itself.
func (h *Handler) parseWebhookChanges(
	w http.ResponseWriter, r *http.Request, hook webhookRow, raw []byte, maySetUp bool,
) (webhookChanges, bool) {
	var body patchWebhookBody
	if len(raw) == 0 || json.Unmarshal(raw, &body) != nil {
		writeError(w, http.StatusBadRequest, "the body must be a JSON object")
		return webhookChanges{}, false
	}
	changes := webhookChanges{}
	if body.Name != nil {
		name, err := cleanWebhookName(*body.Name)
		if err != nil {
			writeError(w, http.StatusBadRequest, "`name` must have 1 to 128 characters")
			return webhookChanges{}, false
		}
		changes.Name = &name
	}
	if body.Description != nil {
		description, err := cleanWebhookDescription(*body.Description)
		if err != nil {
			writeError(w, http.StatusBadRequest, "`description` may have at most 2000 characters")
			return webhookChanges{}, false
		}
		changes.Description = &description
	}
	requested, err := parseTriggerControls(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` must be a non-empty list of provider event names, or [\"*\"] for every event, "+
				"and `allow_variable_overrides` must be true or false")
		return webhookChanges{}, false
	}
	// The events are checked against the stored mode: a custom sender names no
	// provider event, so a filter on it would refuse every call.
	if _, err := resolveControlsForKind(requested, storedAuthMode(hook.asTrigger()), false,
		hook.asTrigger(), true, hook.TargetKind); err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` filters a GitHub or GitLab webhook only: a custom sender names no provider event")
		return webhookChanges{}, false
	}
	if requested.eventsNamed {
		events := requested.events
		changes.EventFilter = &events
	}
	if requested.overridesNamed {
		overrides := requested.overrides
		changes.AllowVariableOverrides = &overrides
	}
	if changes.OnApprovalRequired, err = parseOnApprovalRequired(raw); err != nil {
		writeError(w, http.StatusBadRequest, onApprovalRequiredMessage)
		return webhookChanges{}, false
	}
	if !h.parseWebhookLimits(w, r, raw, &changes, maySetUp) {
		return webhookChanges{}, false
	}
	return changes, true
}

// PauseWebhook stops an active webhook from running. A paused webhook stays
// paused, and the sender gets the single refusal.
func (h *Handler) PauseWebhook(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.ownerOrManager(w, r, route, hook); !ok {
		return
	}
	if hook.State == webhookStatePaused {
		h.writeWebhook(w, r, http.StatusOK, hook)
		return
	}
	paused, err := h.moveWebhookState(r.Context(), route.schema, hook.ID, webhookStateActive, webhookStatePaused)
	if h.failWebhookWrite(w, err, "pause a webhook") {
		return
	}
	h.annotateWebhook(r, webhookActionPause, paused, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, paused)
}

// ResumeWebhook lets a paused webhook run again. A suspended webhook is
// resumed by regenerating its secret (webhook_rotate.go): the old secret is
// not trusted after the owner lost access.
func (h *Handler) ResumeWebhook(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.ownerOrManager(w, r, route, hook)
	if !ok {
		return
	}
	switch hook.State {
	case webhookStateActive:
		h.writeWebhook(w, r, http.StatusOK, hook)
	case webhookStateSuspended:
		if caller.isOwner(hook) {
			h.resumeSuspended(w, r, route, hook, caller.ID)
			return
		}
		// An administrator resumes another member's suspended webhook as a
		// change of owner: the owner lost access, so the administrator takes it
		// (webhook_owner.go), and needs the right to run the agent themself.
		if _, ok := h.writer(w, r, route); !ok {
			return
		}
		h.takeOwnership(w, r, route, hook, caller.ID, takeOptions{audit: webhookActionOwnerAccepted})
	default:
		resumed, err := h.moveWebhookState(r.Context(), route.schema, hook.ID, webhookStatePaused, webhookStateActive)
		if h.failWebhookWrite(w, err, "resume a webhook") {
			return
		}
		h.annotateWebhook(r, webhookActionResume, resumed, route.projectID)
		h.writeWebhook(w, r, http.StatusOK, resumed)
	}
}

// RevokeWebhook revokes a webhook. The row stays as evidence, the secrets are
// removed from the vault, and the address answers like an unknown one.
func (h *Handler) RevokeWebhook(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	actorID, ok := h.ownerWriter(w, r, route, hook)
	if !ok {
		return
	}
	if hook.State == webhookStateRevoked {
		h.writeWebhook(w, r, http.StatusOK, hook)
		return
	}
	revoked, err := h.revokeWebhook(r.Context(), route.schema, hook.ID, actorID)
	if h.failWebhookWrite(w, err, "revoke a webhook") {
		return
	}
	h.voidGrant(r.Context(), route.projectID, hook.ID, repos.WebhookGrantLapseRevoked)
	h.removeRevokedSecrets(r.Context(), route.schema, hook.ID)
	h.annotateWebhook(r, webhookActionRevoke, revoked, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, revoked)
}

// removeRevokedSecrets deletes the vault entries of a revoked webhook under the
// row's lock. The revoke keeps the entry names on the row; they are cleared
// only after the delete worked. When it fails the row stays marked and the
// sweep tries again, so a vault that is down for a moment leaves no secret
// behind for good.
func (h *Handler) removeRevokedSecrets(ctx context.Context, schema string, id uuid.UUID) {
	if h.vault == nil {
		return
	}
	if _, err := h.endOneOverlap(context.WithoutCancel(ctx), schema, id.String()); err != nil {
		h.log().Warn("pipelinetriggers: could not clear a revoked webhook's secret names", "err", err)
	}
}

// deleteWebhookSecrets removes vault entries that a rotation replaced. A
// failure is logged: the row no longer names them.
func (h *Handler) deleteWebhookSecrets(ctx context.Context, names []string) {
	if h.vault == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, name := range names {
		if err := h.vault.DeleteAdminHiddenSecret(ctx, name); err != nil {
			h.log().Warn("pipelinetriggers: could not remove a webhook secret from the vault", "err", err)
		}
	}
}

// MoveWebhookToVersion binds the webhook to another version of the same agent
// or pipeline. The address and the secret stay.
func (h *Handler) MoveWebhookToVersion(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	actorID, ok := h.ownerWriter(w, r, route, hook)
	if !ok {
		return
	}
	raw, err := readSettingsBody(r)
	var body moveWebhookBody
	if err != nil || json.Unmarshal(raw, &body) != nil || !body.VersionID.Valid() {
		writeError(w, http.StatusBadRequest, "`version_id` is required")
		return
	}
	target, ok := h.moveTarget(w, r, route, hook, body.VersionID)
	if !ok {
		return
	}
	if hook.VersionID == target.VersionID {
		h.writeWebhook(w, r, http.StatusOK, hook)
		return
	}
	// The connection check runs here and not again under the row lock that
	// moveWebhookToVersion takes, on purpose. The check asks the credential
	// providers, and a lock held across those calls would stall every other
	// write to the row for as long as a provider is slow. What the check
	// depends on cannot slip through the gap: the owner it checks is the
	// caller, ownerWriter has just compared that with the row, and no route
	// changes the owner of a webhook; the state is read again under the lock
	// (a revoked webhook is refused there). The connections themselves can
	// change at any moment, before or after any lock, so a second check would
	// only narrow the gap, not close it: a run uses the credentials as they
	// are when it starts.
	if h.connectionsRefused(w, r, route.projectID, target.VersionID, actorID) {
		return
	}
	moved, _, err := h.moveWebhookToVersion(r.Context(), route.schema, hook.ID, target)
	if h.failWebhookWrite(w, err, "move a webhook") {
		return
	}
	h.voidGrant(r.Context(), route.projectID, hook.ID, repos.WebhookGrantLapseVersionMoved)
	h.annotateWebhook(r, webhookActionMove, moved, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, moved)
}

// moveTarget resolves the version a webhook moves to and checks that it is
// the same kind, of the same agent or pipeline. It answers the refusal itself.
func (h *Handler) moveTarget(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow, versionID objectids.ApplicationVersionID,
) (runTarget, bool) {
	target, err := h.resolveRunTarget(r.Context(), route.schema, versionID, pipelinesAndAgents)
	switch {
	case errors.Is(err, ErrVersionNotRunnable):
		writeError(w, http.StatusNotFound, "no such pipeline or agent version in this project")
		return runTarget{}, false
	case err != nil:
		h.log().Error("pipelinetriggers: resolve version", "err", err)
		writeError(w, http.StatusInternalServerError, "the version could not be read")
		return runTarget{}, false
	}
	if targetKindOf(target) != hook.TargetKind {
		writeCodedError(w, http.StatusConflict, codeKindDiffers,
			"the chosen version is not the same kind as the webhook was made for")
		return runTarget{}, false
	}
	if target.ApplicationID != hook.ApplicationID {
		writeCodedError(w, http.StatusUnprocessableEntity, codeVersionOtherApp,
			"a webhook can only move to another version of the same agent or pipeline")
		return runTarget{}, false
	}
	return target, true
}

// legacyCreateAllowed is the refusal of a NEW old-style trigger (ADR-0069
// decision 4, issue 4552). The route stays for the rotation of a trigger that
// is live: that acts on the old row only and never touches a webhook. A
// version with no old trigger, or with a revoked one, would get a new old
// address, which ends at the switch; it is answered 409 and points to the
// routes that make a webhook. It reports whether the request goes on.
func (h *Handler) legacyCreateAllowed(
	w http.ResponseWriter, r *http.Request, schema string, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID,
) bool {
	if legacyCreateOpen {
		return true
	}
	previous, err := h.triggerByVersion(r.Context(), schema, versionID)
	switch {
	case err == nil && previous.RevokedAt == nil:
		return true
	case err == nil || errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a new webhook is made with the webhook routes of the version; " +
				"this route only rotates the secret of an old trigger that is still live",
			"code": codeLegacyCreateRefused,
			"webhooks_url": "/api/v2/projects/" + projectID.String() +
				"/application_versions/" + versionID.String() + "/inbound_webhooks",
		})
		return false
	default:
		h.log().Error("pipelinetriggers: read trigger", "err", err)
		writeError(w, http.StatusInternalServerError, "the trigger could not be read")
		return false
	}
}

// webhookParam reads the webhook id out of the route. The plain routes name it
// `webhookID`; the `:action` routes name it `id`, as every other `{id}:action`
// route does, because the spec conformance test compares the spelling of a
// parameter that shares its segment with a literal.
func webhookParam(r *http.Request) string {
	if id := chi.URLParam(r, "webhookID"); id != "" {
		return id
	}
	return chi.URLParam(r, "id")
}

// listFilter says whose webhooks the caller's list holds: every member's for a
// holder of ManagePermission, who may narrow it with `owner_id`, and their own
// and those that wait for them otherwise.
func (h *Handler) listFilter(w http.ResponseWriter, r *http.Request, route webhookRoute) (webhookFilter, bool) {
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return webhookFilter{}, false
	}
	if !caller.Manages {
		return webhookFilter{Owner: caller.ID, WithPending: true}, true
	}
	text := r.URL.Query().Get("owner_id")
	if text == "" {
		return webhookFilter{}, true
	}
	owner, valid := objectids.Param[objectids.UserID](text)
	if !valid {
		writeError(w, http.StatusBadRequest, "`owner_id` must be the id of a member")
		return webhookFilter{}, false
	}
	return webhookFilter{Owner: owner}, true
}
