package pipelinetriggers

// The SETTINGS half of the trigger: create, rotate, reveal and revoke, from the
// pipeline's own "Triggers & schedules" tab.
//
//	GET    /pipeline_triggers/prompt_lib/{projectID}/{versionID}         read
//	POST   /pipeline_triggers/prompt_lib/{projectID}/{versionID}         create or rotate
//	GET    /pipeline_triggers/secret/prompt_lib/{projectID}/{versionID}  reveal
//	DELETE /pipeline_triggers/prompt_lib/{projectID}/{versionID}         revoke
//
// These four ARE session-authenticated and project-gated in the ordinary way;
// only the inbound call in inbound.go is not.
//
// # WHY THERE IS A SEPARATE "REVEAL" ROUTE
//
// The plain read is gated on `models.applications.version.details` and returns
// the trigger's STATE — that one exists, when it was made, when it was last
// used, whether it is revoked — and the URL WITHOUT the secret. Anyone who may
// look at the pipeline may see that.
//
// Handing back the live credential is a different act, so it is a different
// route with the WRITE permission on it. Folding it into the read would mean a
// person with view-only access could copy a working webhook URL for a pipeline
// they cannot edit — and would put a credential into the response of the call
// the settings tab makes on every open, where it would sit in the browser's
// query cache and in any HAR anyone ever exports.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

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

// triggerView is what the settings tab reads.
//
// `secret` is present ONLY on the create/rotate response and on the reveal
// response. It is omitted — not blanked — everywhere else, so a client cannot
// tell an absent secret from an empty one and render a copy button that copies
// nothing.
type triggerView struct {
	Configured bool   `json:"configured"`
	TokenID    string `json:"token_id,omitempty"`
	URL        string `json:"url,omitempty"`
	Secret     string `json:"secret,omitempty"`
	SecretURL  string `json:"secret_url,omitempty"`
	// AuthMode, SignatureHeader and Provider are #970's. They are on the
	// PLAIN read as well as on the credential-bearing ones: the settings
	// dialog has to show which header the sender must be configured with
	// every time it opens, and none of the three is a secret — the header
	// name is public by construction, since the sender sets it.
	AuthMode        string `json:"auth_mode,omitempty"`
	SignatureHeader string `json:"signature_header,omitempty"`
	Provider        string `json:"provider,omitempty"`
	// TargetKind, Events and AllowVariableOverrides are 0142's (controls.go).
	// None is a secret. `events` is omitted when the trigger admits every
	// event, and `allow_variable_overrides` when it is off, so the answer
	// for a version with no trigger stays `{"configured": false}` alone.
	TargetKind             string     `json:"target_kind,omitempty"`
	Events                 []string   `json:"events,omitempty"`
	AllowVariableOverrides bool       `json:"allow_variable_overrides,omitempty"`
	CreatedBy              int64      `json:"created_by,omitempty"`
	CreatedAt              *time.Time `json:"created_at,omitempty"`
	RotatedAt              *time.Time `json:"rotated_at,omitempty"`
	RevokedAt              *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt             *time.Time `json:"last_used_at,omitempty"`
	// OnApprovalRequired is what a run of this trigger does at a step that
	// needs an approval (#1491): the trigger's own value, else the platform
	// default.
	OnApprovalRequired string `json:"on_approval_required,omitempty"`
	// The thread target of a `workspace_thread` trigger (0159), and the
	// execution its last admitted call started.
	threadView
	LastExecutionID string `json:"last_execution_id,omitempty"`
	// The outcome of the run LastExecutionID names, resolved at read time
	// (issue 3552, lastrun.go).
	lastRunView
}

// triggerURL is the inbound path, plus the provider SUFFIX for a preset that
// has one (#970).
//
// The suffix is for the sender's configuration screen — a GitHub webhook form
// is happier with a URL that says what it is — and for nothing else. It is not
// what selects the validation: the stored `auth_mode` is, and the inbound path
// checks any suffix it is given AGAINST the stored provider rather than
// reading a mode out of it.
func triggerURL(projectID objectids.ProjectID, tokenID, provider string) string {
	url := "/api/v2/pipeline_trigger/" + projectID.String() + "/" + tokenID
	if provider != "" && provider != ProviderCustom {
		url += "/" + provider
	}
	return url
}

func viewOf(projectID objectids.ProjectID, trigger triggerRow) triggerView {
	view := triggerView{
		Configured:             true,
		TokenID:                trigger.TokenID,
		URL:                    triggerURL(projectID, trigger.TokenID, trigger.Provider),
		AuthMode:               trigger.AuthMode,
		SignatureHeader:        trigger.SignatureHeader,
		Provider:               trigger.Provider,
		TargetKind:             trigger.TargetKind,
		Events:                 trigger.EventFilter,
		CreatedBy:              trigger.CreatedBy,
		AllowVariableOverrides: trigger.AllowVariableOverrides,
		CreatedAt:              &trigger.CreatedAt,
		RotatedAt:              trigger.RotatedAt,
		RevokedAt:              trigger.RevokedAt,
		LastUsedAt:             trigger.LastUsedAt,
		threadView:             threadViewOf(trigger.TargetKind, trigger.Target),
	}
	if trigger.LastExecutionID != nil {
		view.LastExecutionID = *trigger.LastExecutionID
	}
	return view
}

// triggerViewOf is viewOf with the trigger's on_approval_required (#1491).
func (h *Handler) triggerViewOf(ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, trigger triggerRow) triggerView {
	view := viewOf(projectID, trigger)
	view.OnApprovalRequired = h.viewOnApprovalRequired(ctx, projectID, approvalTargetTrigger, versionID)
	return view
}

// triggerReadViewOf is triggerViewOf with the outcome of the trigger's last
// run (issue 3552), for the reads: a rotate or a revoke answers for the write.
// Only an admitted call stamps `last_execution_id` (stampTriggerUse), so the
// run it names is always the run of the last admitted call.
func (h *Handler) triggerReadViewOf(ctx context.Context, schema string, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, trigger triggerRow) triggerView {
	view := h.triggerViewOf(ctx, projectID, versionID, trigger)
	view.lastRunView = h.viewLastRun(ctx, schema, triggerRunOwner(trigger.ID), trigger.LastExecutionID)
	return view
}

// withSecret adds the credential-bearing fields. `secret_url` is the complete
// thing a person copies; `secret` is the same credential on its own, for the
// header form the tab also shows.
func withSecret(view triggerView, secret string) triggerView {
	view.Secret = secret
	// A SIGNING trigger gets no `secret_url`. The query carrier is a way to
	// PRESENT the bearer secret, and a signing trigger does not accept it —
	// handing one back would be a copy button for a URL that answers 401, and
	// a credential written into proxy logs for nothing.
	if modeSigns(view.AuthMode) {
		return view
	}
	view.SecretURL = view.URL + "?" + TriggerTokenQueryParam + "=" + secret
	return view
}

// GetTrigger reads the trigger's state. It answers 200 with
// `{"configured": false}` when there is none, rather than 404: "this pipeline
// has no trigger" is the normal state of almost every pipeline, and a 404 would
// make the settings tab render an error for it.
func (h *Handler) GetTrigger(w http.ResponseWriter, r *http.Request) {
	schema, projectID, versionID, ok := h.routeTarget(w, r)
	if !ok {
		return
	}
	trigger, err := h.triggerByVersion(r.Context(), schema, objectids.ApplicationVersionIDFromInt64(versionID))
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusOK, triggerView{})
		return
	case err != nil:
		h.log().Error("pipelinetriggers: read trigger", "err", err)
		writeError(w, http.StatusInternalServerError, "the trigger could not be read")
		return
	}
	writeJSON(w, http.StatusOK, h.triggerReadViewOf(r.Context(), schema, objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID), trigger))
}

// RevealTrigger returns the live credential. WRITE-gated; see the file header.
func (h *Handler) RevealTrigger(w http.ResponseWriter, r *http.Request) {
	schema, projectID, versionID, ok := h.routeTarget(w, r)
	if !ok {
		return
	}
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	trigger, err := h.triggerByVersion(r.Context(), schema, objectids.ApplicationVersionIDFromInt64(versionID))
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusOK, triggerView{})
		return
	case err != nil:
		h.log().Error("pipelinetriggers: read trigger", "err", err)
		writeError(w, http.StatusInternalServerError, "the trigger could not be read")
		return
	}
	secret, err := h.vault.LookupAdminHiddenSecret(r.Context(), trigger.SecretName)
	if err != nil {
		// The row exists and the vault has no value for it, or will not open.
		// Both are reported as "rotate it" rather than as a server error,
		// because rotation is the only repair a person can perform and it
		// always works.
		h.log().Error("pipelinetriggers: reveal trigger secret", "err", err)
		writeError(w, http.StatusConflict,
			"the stored credential for this trigger could not be read; rotate the trigger to issue a new one")
		return
	}
	writeJSON(w, http.StatusOK, withSecret(h.triggerReadViewOf(r.Context(), schema, objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID), trigger), secret))
}

// CreateOrRotateTrigger mints a credential. Since ADR-0069 it ROTATES the
// credential of a live old trigger and nothing else: a new webhook is made
// with the webhook routes (webhook_routes.go), and this route answers 409 for
// a version that has no live old trigger (legacyCreateAllowed). Old addresses
// end at the switch to GUIDs, so no new one is made.
//
// It is ONE operation for both acts on purpose. "Create" and "rotate" differ
// only in whether a row was already there, they have the same permission, the
// same effect on any holder of the previous secret, and the same response. Two
// routes would be two chances to implement the rotation half differently from
// the creation half.
//
// The ORDER of the two writes is the part that matters. The vault entry is
// written FIRST and the row second: if the row lands and the vault write then
// fails, a live trigger exists whose secret nobody can ever be shown, and the
// only repair is another rotation. With this order a failed row write leaves an
// orphan vault entry, which is invisible and harmless (and removed at once
// when it can be), and the caller sees an error and retries. The row and its
// on_approval_required action are one transaction, so the action cannot fail
// after the row is committed.
func (h *Handler) CreateOrRotateTrigger(w http.ResponseWriter, r *http.Request) {
	schema, projectID, versionID, ok := h.routeTarget(w, r)
	if !ok {
		return
	}
	if !h.legacyCreateAllowed(w, r, schema, objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID)) {
		return
	}
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	actorID, ok := h.actorID(w, r)
	if !ok {
		return
	}
	// #970: the mode the caller asked for, read BEFORE anything is minted or
	// stored, so a body naming a mode this service does not implement costs
	// nothing and changes nothing.
	raw, err := readSettingsBody(r)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return
	}
	mode, modeNamed, err := parseAuthMode(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"this trigger type is not supported; use `github`, `gitlab` (optionally with `auth_mode: standard_webhooks_hmac`), "+
				"or `auth_mode: hmac_sha256` with the header the sender signs into")
		return
	}
	requested, err := parseTriggerControls(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` must be a non-empty list of provider event names, or [\"*\"] for every event, "+
				"and `allow_variable_overrides` must be true or false")
		return
	}
	onApproval, err := parseOnApprovalRequired(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, onApprovalRequiredMessage)
		return
	}
	requestedThread, err := parseThreadTarget(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	target, err := h.resolveRunTarget(r.Context(), schema, objectids.ApplicationVersionIDFromInt64(versionID), pipelinesAndAgents)
	switch {
	case errors.Is(err, ErrVersionNotRunnable):
		writeError(w, http.StatusNotFound, "no such pipeline or agent version in this project")
		return
	case err != nil:
		h.log().Error("pipelinetriggers: resolve version", "err", err)
		writeError(w, http.StatusInternalServerError, "the pipeline version could not be read")
		return
	}
	if err := requestedThread.triggerKindError(targetKindOf(target)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	previous, previousErr := h.triggerByVersion(r.Context(), schema, objectids.ApplicationVersionIDFromInt64(versionID))
	// A rotation that names no target keeps a re-check target, as it keeps a
	// thread target.
	if !requestedThread.named && previousErr == nil && previous.TargetKind == TargetKindExternalConditionRecheck {
		requestedThread = requestedTarget{named: true, recheck: true, kind: TargetKindExternalConditionRecheck}
	}
	// A ROTATION THAT NAMES NO MODE KEEPS THE ONE THAT IS STORED.
	//
	// This route is one operation for create and rotate, and the rotate button
	// sends no body at all. Without this line the absent body took the create
	// default (bearer/custom), the upsert below wrote all three 0138 columns
	// unconditionally, and a GitHub trigger silently became a token one — the
	// next signed delivery from GitHub was refused, with nothing in the
	// product saying the rotation had changed anything but the secret.
	//
	// Only the body speaks for a change: `modeNamed` is true the moment it
	// carries `type`, `provider`, `auth_mode` or `signature_header`, so the
	// settings dialog can still convert a trigger from one mode to the other
	// through this same route.
	if !modeNamed && previousErr == nil {
		mode = storedAuthMode(previous)
	}
	// THE TARGET (0159). A body with no `target_kind` keeps the stored
	// target, so the rotate button keeps a thread target. A thread target,
	// new or kept, is checked again: the rotation makes the caller the
	// trigger's creator, so the caller must be able to write to the thread.
	if !requestedThread.named && previousErr == nil && previous.TargetKind == TargetKindWorkspaceThread {
		requestedThread = requestedTarget{named: true, thread: true, target: previous.Target}
	}
	kind := targetKindOf(target)
	// One trigger per version: a re-check trigger and an ordinary one replace
	// each other silently, so a create that would turn one into the other is
	// refused. Revoke the stored trigger first, or use another version.
	if previousErr == nil && previous.RevokedAt == nil &&
		(previous.TargetKind == TargetKindExternalConditionRecheck) != requestedThread.recheck {
		writeError(w, http.StatusConflict,
			"this version already has a trigger of another kind; revoke it first, or use another version")
		return
	}
	if requestedThread.recheck {
		// HMAC mode only (A1.7): a bearer secret in a URL would sit in proxy
		// logs, and the target is GitHub's webhook.
		if mode.AuthMode != AuthModeHMACSHA256 || mode.Provider != ProviderGitHub {
			writeError(w, http.StatusBadRequest,
				"`target_kind: external_condition_recheck` takes a GitHub webhook signed with HMAC: use `type: github`")
			return
		}
		kind = TargetKindExternalConditionRecheck
	}
	var thread threadTarget
	if requestedThread.thread {
		if thread, ok = h.checkThreadTarget(w, r, objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID), requestedThread); !ok {
			return
		}
		kind = TargetKindWorkspaceThread
	}
	controls, err := resolveControlsForKind(requested, mode, modeNamed, previous, previousErr == nil, kind)
	if errors.Is(err, errInvalidRecheckEvents) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest,
			"`events` filters a GitHub or GitLab trigger only: a custom sender names no provider event")
		return
	}
	tokenID, secret, hash, err := newCredential(mode)
	if err != nil {
		h.log().Error("pipelinetriggers: mint credential", "err", err)
		writeError(w, http.StatusInternalServerError, "a trigger credential could not be created")
		return
	}
	secretName := vaultSecretName(tokenID)
	if err := h.vault.StoreAdminHiddenSecret(r.Context(), secretName, secret); err != nil {
		h.log().Error("pipelinetriggers: store credential", "err", err)
		writeError(w, http.StatusInternalServerError, "the trigger credential could not be stored")
		return
	}
	// The trigger row and its approval action are ONE transaction. A failed
	// action save after a committed row would rotate the secret without
	// showing it, and lock every sender out; this way a failure changes
	// nothing in the database, and the caller still holds a working secret.
	var trigger triggerRow
	err = pgx.BeginFunc(r.Context(), h.pool, func(tx pgx.Tx) error {
		var writeErr error
		trigger, writeErr = upsertTrigger(r.Context(), tx, schema,
			target.ApplicationID, objectids.ApplicationVersionIDFromInt64(versionID), actorID, tokenID, hash, secretName, mode, controls, thread)
		if writeErr != nil {
			return writeErr
		}
		return saveOnApprovalRequired(r.Context(), tx, objectids.ProjectIDFromInt64(projectID), approvalTargetTrigger, objectids.ApplicationVersionIDFromInt64(versionID), actorID, onApproval)
	})
	if err != nil {
		h.log().Error("pipelinetriggers: write trigger", "err", err)
		// Nothing references the new vault entry: remove it.
		if deleteErr := h.vault.DeleteAdminHiddenSecret(r.Context(), secretName); deleteErr != nil {
			h.log().Warn("pipelinetriggers: could not remove the unused credential", "err", deleteErr)
		}
		writeError(w, http.StatusInternalServerError, "the trigger could not be saved")
		return
	}
	// The superseded secret is removed only AFTER the new row is committed. A
	// delete before the commit would leave a window in which the old secret is
	// gone and the new row is not there — every holder refused, with nothing to
	// roll back to.
	if previousErr == nil && previous.SecretName != secretName {
		if err := h.vault.DeleteAdminHiddenSecret(r.Context(), previous.SecretName); err != nil {
			h.log().Warn("pipelinetriggers: could not remove the superseded credential", "err", err)
		}
	}
	h.annotate(r, controls.TargetKind, objectids.ApplicationVersionIDFromInt64(versionID), target.Name, objectids.ProjectIDFromInt64(projectID))
	writeJSON(w, http.StatusOK, withSecret(h.triggerViewOf(r.Context(), objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID), trigger), secret))
}

// RevokeTrigger makes the credential unusable and keeps the row.
//
// The vault entry is deleted too, so the secret cannot be revealed again after
// revocation. The ROW stays: a revoked trigger is the evidence that answers
// "was this live last Tuesday", and the inbound path refuses any row whose
// `revoked_at` is set.
func (h *Handler) RevokeTrigger(w http.ResponseWriter, r *http.Request) {
	schema, projectID, versionID, ok := h.routeTarget(w, r)
	if !ok {
		return
	}
	actorID, ok := h.actorID(w, r)
	if !ok {
		return
	}
	trigger, err := h.revokeTrigger(r.Context(), schema, objectids.ApplicationVersionIDFromInt64(versionID), actorID)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "this version has no trigger")
		return
	case err != nil:
		h.log().Error("pipelinetriggers: revoke trigger", "err", err)
		writeError(w, http.StatusInternalServerError, "the trigger could not be revoked")
		return
	}
	if h.vault != nil {
		if err := h.vault.DeleteAdminHiddenSecret(r.Context(), trigger.SecretName); err != nil {
			h.log().Warn("pipelinetriggers: could not remove the revoked credential", "err", err)
		}
	}
	h.annotate(r, trigger.TargetKind, objectids.ApplicationVersionIDFromInt64(versionID), "", objectids.ProjectIDFromInt64(projectID))
	writeJSON(w, http.StatusOK, h.triggerViewOf(r.Context(), objectids.ProjectIDFromInt64(projectID), objectids.ApplicationVersionIDFromInt64(versionID), trigger))
}

// routeTarget resolves and validates the two path segments every settings route
// carries. It answers the refusal itself and reports whether the caller may
// continue.
func (h *Handler) routeTarget(w http.ResponseWriter, r *http.Request) (string, int64, int64, bool) {
	if h.pool == nil {
		writeError(w, http.StatusServiceUnavailable, "triggers are not available on this deployment")
		return "", 0, 0, false
	}
	projectIDText := chi.URLParam(r, "projectID")
	schema, err := tenantschema.Quote(projectIDText)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid project id")
		return "", 0, 0, false
	}
	projectID, err := objectids.ParseProjectID(projectIDText)
	if err != nil || !projectID.Valid() {
		writeError(w, http.StatusBadRequest, "invalid project id")
		return "", 0, 0, false
	}
	versionID, err := objectids.ParseApplicationVersionID(chi.URLParam(r, "versionID"))
	if err != nil || !versionID.Valid() {
		writeError(w, http.StatusBadRequest, "invalid version id")
		return "", 0, 0, false
	}
	return schema, projectID.Int64(), versionID.Int64(), true
}

// actorID is the authenticated caller's user id.
//
// It is taken from the CONTEXT the Auth middleware wrote and never from the
// body. `created_by` and `author_id` decide what an unattended run may do, so a
// caller-supplied value there would be self-service impersonation.
func (h *Handler) actorID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication is required")
		return 0, false
	}
	raw := user.UserID
	if raw == "" {
		raw = user.ID
	}
	actorID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || actorID <= 0 {
		writeError(w, http.StatusUnauthorized, "this caller has no user identity")
		return 0, false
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
		EntityID:   audit.ID(versionID.Int64()),
		EntityName: name,
		ProjectID:  audit.ID(projectID),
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
