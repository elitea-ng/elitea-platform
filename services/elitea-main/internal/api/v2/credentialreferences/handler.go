// Package credentialreferences serves the credential reference admin API
// and the agent toolkit bindings (ADR-0039, issue #1124):
//
//	GET    /api/v2/console/credential_references?project_id=N
//	POST   /api/v2/console/credential_references                 {"project_id", "provider_type", "target_identity", "class", "backend", "locator", "generation"}
//	GET    /api/v2/console/credential_references/{id}
//	POST   /api/v2/console/credential_references/{id}:activate   {}
//	POST   /api/v2/console/credential_references/{id}:retire     {}
//	POST   /api/v2/console/credential_references/{id}:rotate     {"material"}
//	POST   /api/v2/console/credential_references/{id}:cancel_rotation {}
//	POST   /api/v2/console/credential_references/{id}:attach     {"project_id", "toolkit_id"}
//	POST   /api/v2/console/credential_references/{id}:detach     {"project_id", "toolkit_id"}
//	PUT    /api/v2/console/agent_identities/{id}/toolkits/{toolkit_id}  {"project_id"}
//	DELETE /api/v2/console/agent_identities/{id}/toolkits/{toolkit_id}  {"project_id"}
//
// router.go mounts these only when RouterConfig.CredentialReferencesAdmin is
// set, which the composition root does only with credential governance on.
// The permission gates live in router.go; this package assumes they passed.
// The actor is always the authenticated caller, never a body field.
package credentialreferences

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

const maxBodyBytes = 4 << 10

// Store is the credential reference store (*repos.CredentialReferences).
type Store interface {
	Get(ctx context.Context, id string) (repos.CredentialReferenceRecord, error)
	List(ctx context.Context, filter repos.CredentialReferenceFilter) ([]repos.CredentialReferenceRecord, error)
	Transition(ctx context.Context, id string, action repos.CredentialReferenceAction, actor string) (repos.CredentialReferenceRecord, error)
	Attach(ctx context.Context, referenceID string, target repos.ToolkitAttachment, actor string) (repos.ToolkitAttachmentResult, error)
	Detach(ctx context.Context, referenceID string, target repos.ToolkitAttachment, actor string) (repos.ToolkitAttachmentResult, error)
	PinToolkit(ctx context.Context, agentBindingID string, target repos.ToolkitAttachment, actor string) (repos.AgentToolkitPin, error)
	UnpinToolkit(ctx context.Context, agentBindingID string, target repos.ToolkitAttachment, actor string) error
	StageReference(ctx context.Context, staged repos.StagedReference, newID func() string) (repos.StageResult, error)
}

var _ Store = (*repos.CredentialReferences)(nil)

// Handler serves the routes.
type Handler struct {
	store Store
	// locators and providers serve Create (WithCreate); ids is a test seam
	// for new ids.
	locators  Locators
	providers Providers
	ids       func() string
	// rotator serves Rotate (WithRotate).
	rotator Rotator
	// retirer retires the secret version a transition superseded
	// (WithSecretRetire). Without it the version stays in the store.
	retirer SecretRetirer
}

// WithSecretRetire makes :activate, :retire and :cancel_rotation retire
// the secret version they take out of use (#1505).
func (h *Handler) WithSecretRetire(retirer SecretRetirer) *Handler {
	if h != nil {
		h.retirer = retirer
	}
	return h
}

// New builds the handler. A nil store is refused.
func New(store Store) (*Handler, error) {
	if store == nil {
		return nil, errors.New("credential references admin: a store is required")
	}
	return &Handler{store: store}, nil
}

type referenceView struct {
	ID               string              `json:"id"`
	TenantProjectID  objectids.ProjectID `json:"tenant_project_id"`
	Class            string              `json:"class"`
	Backend          string              `json:"backend"`
	Locator          string              `json:"locator"`
	ProviderType     string              `json:"provider_type"`
	TargetBindingID  string              `json:"target_binding_id"`
	TargetIdentity   string              `json:"target_identity"`
	Generation       int64               `json:"generation"`
	State            string              `json:"state"`
	StagedBy         *string             `json:"staged_by"`
	ActivatedBy      *string             `json:"activated_by"`
	LastTransitionBy *string             `json:"last_transition_by"`
	MigratedFrom     *string             `json:"migrated_from"`
	CreatedAt        string              `json:"created_at"`
	UpdatedAt        string              `json:"updated_at"`
	// PendingRotation is a written secret version that waits for :activate
	// by a second operator (#1505); absent when none.
	PendingRotation *rotationView `json:"pending_rotation,omitempty"`
}

type rotationView struct {
	Locator    string `json:"locator"`
	Generation int64  `json:"generation"`
	StagedBy   string `json:"staged_by"`
	StagedAt   string `json:"staged_at"`
}

func rotationOf(p *repos.PendingRotation) *rotationView {
	if p == nil {
		return nil
	}
	return &rotationView{Locator: p.Locator, Generation: p.Generation, StagedBy: p.StagedBy, StagedAt: p.StagedAt.UTC().Format(time.RFC3339Nano)}
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func view(r repos.CredentialReferenceRecord) referenceView {
	return referenceView{
		ID: r.ID, TenantProjectID: r.TenantProjectID, Class: string(r.Class), Backend: r.Backend,
		Locator: r.Locator, ProviderType: r.ProviderType, TargetBindingID: r.TargetBindingID,
		TargetIdentity: r.TargetIdentity, Generation: r.Generation, State: string(r.State),
		StagedBy: optional(r.StagedBy), ActivatedBy: optional(r.ActivatedBy),
		LastTransitionBy: optional(r.LastTransitionBy), MigratedFrom: optional(r.MigratedFrom),
		CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339Nano),
		PendingRotation: pendingOf(r),
	}
}

// pendingOf shows a pending rotation on an active reference only. Retire
// clears it; this also hides one that a row written before that rule kept.
func pendingOf(r repos.CredentialReferenceRecord) *rotationView {
	if r.State != credentialgrant.ReferenceActive {
		return nil
	}
	return rotationOf(r.Rotation)
}

// List serves GET /console/credential_references.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if query.Get("project_id") == "" {
		writeError(w, http.StatusBadRequest, "project_id is required")
		return
	}
	// Text that is not a project GUID lists the references of a project that
	// does not exist: nothing.
	projectID, known := objectids.Param[objectids.ProjectID](query.Get("project_id"))
	if !known {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []referenceView{}})
		return
	}
	filter := repos.CredentialReferenceFilter{TenantProjectID: projectID, State: credentialgrant.ReferenceState(query.Get("state"))}
	switch filter.State {
	case "", credentialgrant.ReferenceStaged, credentialgrant.ReferenceActive, credentialgrant.ReferenceRetiring, credentialgrant.ReferenceRetired:
	default:
		writeError(w, http.StatusBadRequest, "invalid state")
		return
	}
	for name, into := range map[string]*int{"limit": &filter.Limit, "offset": &filter.Offset} {
		raw := query.Get(name)
		if raw == "" {
			continue
		}
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || (name == "limit" && (value < 1 || value > 200)) {
			writeError(w, http.StatusBadRequest, "invalid limit or offset")
			return
		}
		*into = value
	}
	rows, err := h.store.List(r.Context(), filter)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	views := make([]referenceView, 0, len(rows))
	for _, row := range rows {
		views = append(views, view(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": views})
}

// Get serves GET /console/credential_references/{id}.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	rec, err := h.store.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view(rec))
}

func (h *Handler) transition(action repos.CredentialReferenceAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := actor(w, r)
		if !ok {
			return
		}
		var body struct{}
		if !decode(w, r, &body) {
			return
		}
		rec, err := h.store.Transition(r.Context(), pathID(r, string(action)), action, who)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if rec.Superseded != nil && h.retirer != nil {
			// After the commit and the cache invalidation: the broker no
			// longer reads this version.
			h.retirer.RetireSuperseded(r.Context(), rec, who)
		}
		writeJSON(w, http.StatusOK, view(rec))
	}
}

// Activate serves POST …/{id}:activate. The caller must not be the stager.
func (h *Handler) Activate(w http.ResponseWriter, r *http.Request) {
	h.transition(repos.CredentialReferenceActivate)(w, r)
}

// Retire serves POST …/{id}:retire. It also cancels a pending rotation.
func (h *Handler) Retire(w http.ResponseWriter, r *http.Request) {
	h.transition(repos.CredentialReferenceRetire)(w, r)
}

// CancelRotation serves POST …/{id}:cancel_rotation: it clears a pending
// rotation and retires its secret version (#1505).
func (h *Handler) CancelRotation(w http.ResponseWriter, r *http.Request) {
	h.transition(repos.CredentialReferenceCancelRotation)(w, r)
}

type toolkitBody struct {
	ProjectID objectids.ProjectID `json:"project_id"`
	ToolkitID objectids.ToolkitID `json:"toolkit_id"`
}

type attachmentView struct {
	ProjectID             objectids.ProjectID `json:"project_id"`
	ToolkitID             objectids.ToolkitID `json:"toolkit_id"`
	Field                 string              `json:"field"`
	CredentialReferenceID *string             `json:"credential_reference_id"`
	ToolkitDigest         string              `json:"toolkit_digest"`
}

func (h *Handler) attachment(verb string, write func(context.Context, string, repos.ToolkitAttachment, string) (repos.ToolkitAttachmentResult, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := actor(w, r)
		if !ok {
			return
		}
		var body toolkitBody
		if !decode(w, r, &body) {
			return
		}
		if !body.ProjectID.Valid() || !body.ToolkitID.Valid() {
			writeError(w, http.StatusBadRequest, "project_id and toolkit_id are required")
			return
		}
		result, err := write(r.Context(), pathID(r, verb), repos.ToolkitAttachment{ProjectID: body.ProjectID, ToolkitID: body.ToolkitID}, who)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, attachmentView{
			ProjectID: result.ProjectID, ToolkitID: result.ToolkitID, Field: result.Field,
			CredentialReferenceID: optional(result.CredentialReferenceID),
			ToolkitDigest:         hex.EncodeToString(result.ToolkitDigest[:]),
		})
	}
}

// Attach serves POST …/{id}:attach. It edits the toolkit, so the toolkit's
// digest changes and an agent toolkit binding must be pinned again.
func (h *Handler) Attach(w http.ResponseWriter, r *http.Request) {
	h.attachment("attach", h.store.Attach)(w, r)
}

// Detach serves POST …/{id}:detach.
func (h *Handler) Detach(w http.ResponseWriter, r *http.Request) {
	h.attachment("detach", h.store.Detach)(w, r)
}

type pinBody struct {
	ProjectID objectids.ProjectID `json:"project_id"`
}

type pinView struct {
	AgentBindingID  string              `json:"agent_binding_id"`
	TenantProjectID objectids.ProjectID `json:"tenant_project_id"`
	ToolkitID       objectids.ToolkitID `json:"toolkit_id"`
	ToolkitDigest   string              `json:"toolkit_digest"`
}

func pinTarget(w http.ResponseWriter, r *http.Request) (repos.ToolkitAttachment, bool) {
	toolkitID, ok := objectids.Param[objectids.ToolkitID](chi.URLParam(r, "toolkitID"))
	if !ok {
		// A number answers as a GUID that no toolkit has.
		writeError(w, http.StatusNotFound, "toolkit not found")
		return repos.ToolkitAttachment{}, false
	}
	var body pinBody
	if !decode(w, r, &body) {
		return repos.ToolkitAttachment{}, false
	}
	// A DELETE may name the project in the query instead of a body.
	if raw := r.URL.Query().Get("project_id"); raw != "" && body.ProjectID.IsZero() {
		body.ProjectID, _ = objectids.Param[objectids.ProjectID](raw)
	}
	if !body.ProjectID.Valid() {
		writeError(w, http.StatusBadRequest, "project_id is required")
		return repos.ToolkitAttachment{}, false
	}
	return repos.ToolkitAttachment{ProjectID: body.ProjectID, ToolkitID: toolkitID}, true
}

// PinToolkit serves PUT /console/agent_identities/{id}/toolkits/{toolkitID}:
// it binds the toolkit to the agent binding at its current stored digest.
func (h *Handler) PinToolkit(w http.ResponseWriter, r *http.Request) {
	who, ok := actor(w, r)
	if !ok {
		return
	}
	target, ok := pinTarget(w, r)
	if !ok {
		return
	}
	pin, err := h.store.PinToolkit(r.Context(), chi.URLParam(r, "id"), target, who)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pinView{
		AgentBindingID: pin.AgentBindingID, TenantProjectID: pin.TenantProjectID, ToolkitID: pin.ToolkitID,
		ToolkitDigest: hex.EncodeToString(pin.ToolkitDigest[:]),
	})
}

// UnpinToolkit serves DELETE /console/agent_identities/{id}/toolkits/{toolkitID}.
func (h *Handler) UnpinToolkit(w http.ResponseWriter, r *http.Request) {
	who, ok := actor(w, r)
	if !ok {
		return
	}
	target, ok := pinTarget(w, r)
	if !ok {
		return
	}
	if err := h.store.UnpinToolkit(r.Context(), chi.URLParam(r, "id"), target, who); err != nil {
		writeStoreError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// pathID reads {id} without its `:verb` suffix.
func pathID(r *http.Request, verb string) string {
	return strings.TrimSuffix(chi.URLParam(r, "id"), ":"+verb)
}

// actor is the resolved auth_core user id the permission gate stamped.
func actor(w http.ResponseWriter, r *http.Request) (string, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return "", false
	}
	if strings.TrimSpace(user.UserID) == "" {
		writeError(w, http.StatusForbidden, "the caller has no resolved user id")
		return "", false
	}
	return user.UserID, true
}

// decode reads a JSON object with no unknown field. An empty body is `{}`.
func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	return decodeWithin(w, r, into, maxBodyBytes)
}

// decodeWithin is decode with its own body limit.
func decodeWithin(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if errors.Is(err, io.EOF) {
		return true
	}
	if err != nil || decoder.More() {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, credentialgrant.ErrReferenceNotFound), errors.Is(err, repos.ErrToolkitNotFound),
		errors.Is(err, repos.ErrAgentBindingNotUsable):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, repos.ErrCredentialReferenceSelfActive), errors.Is(err, repos.ErrCredentialReferenceActor),
		errors.Is(err, repos.ErrCredentialReferenceSelfRotation):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, repos.ErrCredentialReferenceNotRotatable), errors.Is(err, repos.ErrCredentialReferenceRotationPending),
		errors.Is(err, repos.ErrCredentialReferenceNoRotation):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, repos.ErrCredentialReferenceTransition), errors.Is(err, repos.ErrCredentialReferenceNoStager),
		errors.Is(err, repos.ErrCredentialReferenceRetired), errors.Is(err, repos.ErrCredentialReferenceTenant),
		errors.Is(err, repos.ErrCredentialReferenceIncomplete),
		errors.Is(err, repos.ErrCredentialReferenceProvider), errors.Is(err, repos.ErrToolkitNoConfigurationRef),
		errors.Is(err, repos.ErrToolkitConfigurationAmbiguous), errors.Is(err, repos.ErrToolkitPrivateConfiguration),
		errors.Is(err, repos.ErrToolkitAttachedElsewhere):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "credential references admin: internal error")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
