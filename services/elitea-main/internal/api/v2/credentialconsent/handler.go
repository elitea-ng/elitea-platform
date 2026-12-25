// Package credentialconsent serves the provider OAuth consent flow of
// ADR-0039 decision 3 (issue #1121):
//
//	POST /api/v2/credential_consent/{provider}:start
//	GET  /api/v2/credential_consent/{provider}:callback
//
// Start answers the provider authorization URL for one (tenant project,
// agent binding, target binding), named by the two ids or by the
// authorization_reference of an AUTHORIZATION_REQUIRED pause (#1123),
// which opens only for the caller in that project. The state, the PKCE
// verifier and the exact redirect URI stay server side
// (internal/provideroauth). The provider redirects the user's browser to
// the callback, which consumes the state once, exchanges the code and
// seals the grant with a security audit event.
//
// The provider "entra" is the re-consent of a governed run paused by an
// Entra exchange (#1477, entra.go): start takes a `car_` reference, the
// user signs in again, and the callback resumes the run.
//
// router.go mounts the routes only when RouterConfig.CredentialConsent is
// set, which the composition root does only with credential governance on.
// Start is gated on models.credentials.governed.use in the body's project;
// the callback resolves the same permission in the state's project before
// it exchanges the code. No response holds a token, a code or a verifier.
package credentialconsent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
)

const maxStartBody = 4 << 10

// Flow is the consent flow (*provideroauth.Consent).
type Flow interface {
	Start(ctx context.Context, r provideroauth.StartRequest) (provideroauth.StartResult, error)
	Callback(ctx context.Context, r provideroauth.CallbackRequest, authorize provideroauth.Authorize) (provideroauth.CallbackResult, error)
	RecordRefusal(ctx context.Context, userID objectids.UserID, provider, reason string) error
}

// AuthorizationReferences opens the authorization_reference of an
// AUTHORIZATION_REQUIRED pause (*governedmcp.References, issue #1123) for
// the authenticated user in the tenant project the body names. Any error
// is a reference that is not the caller's to use.
type AuthorizationReferences interface {
	Open(reference string, tenantProjectID objectids.ProjectID, userID objectids.UserID) (provideroauth.AuthorizationRequirement, error)
}

// Handler serves the consent routes.
type Handler struct {
	flow       Flow
	references AuthorizationReferences
	// entra serves the Entra re-consent of a paused run (#1477,
	// WithEntraConsent); nil without it.
	entra  *entraConsent
	logger *slog.Logger
}

// Option configures a Handler.
type Option func(*Handler)

// WithAuthorizationReferences lets Start take an authorization_reference
// in place of the two binding ids. Without it a reference is refused.
func WithAuthorizationReferences(references AuthorizationReferences) Option {
	return func(h *Handler) { h.references = references }
}

// New builds the handler. It needs a provider consent flow, the Entra
// re-consent (WithEntraConsent), or both.
func New(flow Flow, logger *slog.Logger, opts ...Option) (*Handler, error) {
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handler{flow: flow, logger: logger}
	for _, opt := range opts {
		opt(h)
	}
	if h.flow == nil && h.entra == nil {
		return nil, errors.New("credential consent: a consent flow is required")
	}
	return h, nil
}

type startBody struct {
	ProjectID       objectids.ProjectID `json:"project_id"`
	AgentBindingID  string              `json:"agent_binding_id"`
	TargetBindingID string              `json:"target_binding_id"`
	// AuthorizationReference replaces the two binding ids (#1123).
	AuthorizationReference string `json:"authorization_reference"`
}

type startKey struct{}

// DecodeStart reads the start body once and keeps it in the request
// context, so the permission gate can read the project from it
// (StartProject) and Start reads the same value.
func DecodeStart(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxStartBody+1))
		if err != nil || len(raw) > maxStartBody {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		var body startBody
		if err := decoder.Decode(&body); err != nil || !body.ProjectID.Valid() {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), startKey{}, body)))
	})
}

// StartProject is the permission gate's project: the decoded body's
// project_id.
func StartProject(r *http.Request) (string, bool) {
	body, ok := r.Context().Value(startKey{}).(startBody)
	if !ok || !body.ProjectID.Valid() {
		return "", false
	}
	return body.ProjectID.String(), true
}

func provider(r *http.Request, suffix string) string {
	return strings.TrimSuffix(chi.URLParam(r, "provider"), suffix)
}

type startView struct {
	AuthorizationURL string `json:"authorization_url"`
	ExpiresAt        string `json:"expires_at"`
}

// Start serves POST /credential_consent/{provider}:start. It runs behind
// DecodeStart and the permission gate.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	body, ok := r.Context().Value(startKey{}).(startBody)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	userID, ok := objectids.Param[objectids.UserID](user.UserID)
	if !ok {
		writeError(w, http.StatusForbidden, "the caller has no resolved user id")
		return
	}
	if isEntra(provider(r, ":start")) {
		h.startEntra(w, r, body, userID)
		return
	}
	if h.flow == nil {
		writeError(w, http.StatusNotFound, "no OAuth application is configured for this provider")
		return
	}
	start := provideroauth.StartRequest{
		UserID: userID, Provider: provider(r, ":start"), TenantProjectID: body.ProjectID,
		AgentBindingID: body.AgentBindingID, TargetBindingID: body.TargetBindingID,
	}
	if body.AuthorizationReference != "" {
		if !h.resolveReference(body, &start) {
			writeError(w, http.StatusBadRequest, "the authorization reference is not valid for this request")
			return
		}
	}
	result, err := h.flow.Start(r.Context(), start)
	switch {
	case err == nil:
	case errors.Is(err, provideroauth.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid consent request")
		return
	case errors.Is(err, provideroauth.ErrProviderNotConfigured):
		writeError(w, http.StatusNotFound, "no OAuth application is configured for this provider")
		return
	case errors.Is(err, provideroauth.ErrTargetNotFound):
		writeError(w, http.StatusNotFound, "no such target binding for this provider in the project")
		return
	case errors.Is(err, provideroauth.ErrBindingNotUsable):
		writeError(w, http.StatusConflict, "the agent binding is not active in the project")
		return
	default:
		h.logger.ErrorContext(r.Context(), "credential consent start failed", "error", err)
		writeError(w, http.StatusInternalServerError, "credential consent: internal error")
		return
	}
	writeJSON(w, http.StatusOK, startView{
		AuthorizationURL: result.AuthorizationURL, ExpiresAt: result.ExpiresAt.UTC().Format(time.RFC3339Nano),
	})
}

// resolveReference fills start's bindings from the authorization reference
// of an AUTHORIZATION_REQUIRED pause, so the paused turn's user consents to
// exactly the grant the broker asked for. The reference must open for the
// caller in the body's project and name the path's provider, and the body
// must not also name bindings: a reference never widens to another target.
func (h *Handler) resolveReference(body startBody, start *provideroauth.StartRequest) bool {
	if h.references == nil || body.AgentBindingID != "" || body.TargetBindingID != "" {
		return false
	}
	requirement, err := h.references.Open(body.AuthorizationReference, body.ProjectID, start.UserID)
	if err != nil || requirement.Key.Provider != start.Provider || requirement.Key.TenantProjectID != body.ProjectID ||
		requirement.Key.SubjectUserID != start.UserID {
		return false
	}
	start.AgentBindingID, start.TargetBindingID = requirement.Key.AgentBindingID, requirement.Key.TargetBindingID
	return true
}

type callbackView struct {
	Status          string              `json:"status"`
	Provider        string              `json:"provider"`
	ProjectID       objectids.ProjectID `json:"project_id"`
	AgentBindingID  string              `json:"agent_binding_id"`
	TargetBindingID string              `json:"target_binding_id,omitempty"`
	// ConversationUUID and ExecutionID name the run an Entra re-consent
	// resumed (#1477).
	ConversationUUID string `json:"conversation_uuid,omitempty"`
	ExecutionID      string `json:"execution_id,omitempty"`
}

// errNotPermitted refuses a callback whose caller lost the permission.
var errNotPermitted = errors.New("credential consent: the caller may not consent in the project")

// Callback serves GET /credential_consent/{provider}:callback. resolver
// resolves the caller's permissions in the state's project.
func (h *Handler) Callback(resolver auth.PermissionResolver, mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		name := provider(r, ":callback")
		if isEntra(name) {
			h.callbackEntra(w, r, user, resolver, mode)
			return
		}
		if h.flow == nil {
			writeError(w, http.StatusNotFound, "no OAuth application is configured for this provider")
			return
		}
		query := r.URL.Query()
		authorize := func(ctx context.Context, tenantProject objectids.ProjectID) (objectids.UserID, error) {
			if resolver == nil {
				return objectids.UserID{}, errNotPermitted
			}
			resolution, err := resolver.ResolvePermissions(ctx, user, mode, tenantProject.String())
			if errors.Is(err, auth.ErrPermissionDenied) {
				return objectids.UserID{}, errNotPermitted
			}
			if err != nil {
				return objectids.UserID{}, err
			}
			for _, p := range resolution.Permissions {
				if p == credentialgrant.PermissionUse {
					return resolution.UserID, nil
				}
			}
			return objectids.UserID{}, errNotPermitted
		}
		result, err := h.flow.Callback(r.Context(), provideroauth.CallbackRequest{
			Provider: name, State: query.Get("state"), Code: query.Get("code"), ProviderError: query.Get("error"),
		}, authorize)
		switch {
		case err == nil:
		case errors.Is(err, provideroauth.ErrProviderNotConfigured):
			writeError(w, http.StatusNotFound, "no OAuth application is configured for this provider")
			return
		case errors.Is(err, provideroauth.ErrStateInvalid):
			h.refusal(r.Context(), user, name, "consent.state_invalid")
			writeError(w, http.StatusBadRequest, "the consent request is unknown, expired or already used")
			return
		case errors.Is(err, provideroauth.ErrConsentDenied):
			h.refusal(r.Context(), user, name, "consent.declined")
			writeError(w, http.StatusForbidden, "the provider did not grant consent")
			return
		case errors.Is(err, errNotPermitted):
			h.refusal(r.Context(), user, name, "consent.permission_missing")
			writeError(w, http.StatusForbidden, "insufficient permissions")
			return
		case errors.Is(err, provideroauth.ErrInvalidGrant), errors.Is(err, provideroauth.ErrProviderRejected):
			h.refusal(r.Context(), user, name, "consent.code_rejected")
			writeError(w, http.StatusBadGateway, "the provider refused the authorization code")
			return
		case errors.Is(err, provideroauth.ErrSiteNotAccessible):
			// Atlassian 3LO (#1464): the user granted other sites.
			h.refusal(r.Context(), user, name, "consent.site_not_covered")
			writeError(w, http.StatusConflict, "the consent does not cover the target site; consent again and select that site")
			return
		case errors.Is(err, provideroauth.ErrProviderUnavailable):
			writeError(w, http.StatusBadGateway, "the provider token endpoint is unavailable")
			return
		case errors.Is(err, provideroauth.ErrTargetNotFound):
			h.refusal(r.Context(), user, name, "consent.target_missing")
			writeError(w, http.StatusNotFound, "no such target binding for this provider in the project")
			return
		case errors.Is(err, provideroauth.ErrBindingNotUsable):
			h.refusal(r.Context(), user, name, "consent.binding_not_usable")
			writeError(w, http.StatusConflict, "the agent binding is not active in the project")
			return
		case errors.Is(err, provideroauth.ErrGrantConflict):
			h.refusal(r.Context(), user, name, "consent.conflict")
			writeError(w, http.StatusConflict, "another consent for this grant completed first; start consent again")
			return
		case errors.Is(err, provideroauth.ErrInvalid):
			// The exchange succeeded but the provider answered no access token.
			h.refusal(r.Context(), user, name, "consent.token_invalid")
			writeError(w, http.StatusBadGateway, "the provider answered without an access token")
			return
		default:
			h.logger.ErrorContext(r.Context(), "credential consent callback failed", "error", err)
			writeError(w, http.StatusInternalServerError, "credential consent: internal error")
			return
		}
		writeJSON(w, http.StatusOK, callbackView{
			Status: "connected", Provider: result.Provider, ProjectID: result.TenantProjectID,
			AgentBindingID: result.AgentBindingID, TargetBindingID: result.TargetBindingID,
		})
	}
}

// refusal audits a refused callback. The answer does not wait on it: the
// state is already consumed and nothing was written.
func (h *Handler) refusal(ctx context.Context, user auth.User, provider, reason string) {
	userID, ok := objectids.Param[objectids.UserID](user.UserID)
	if !ok {
		return
	}
	if h.flow == nil {
		// Entra re-consent alone (#1477): no provider consent custody to
		// audit in. The refusal is logged without any value.
		h.logger.InfoContext(ctx, "credential consent refused", "provider", provider, "reason", reason, "user_id", userID)
		return
	}
	if err := h.flow.RecordRefusal(ctx, userID, provider, reason); err != nil {
		h.logger.WarnContext(ctx, "credential consent refusal was not audited", "reason", reason, "error", err)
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
