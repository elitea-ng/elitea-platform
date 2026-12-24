// Package projectauditexport serves a project's own export sinks (ADR-0058
// section 6 "Export sinks", decision 7; story E4.13a, issue 2400):
//
//	GET    /api/v2/projects/{projectID}/audit_export/sinks                 the project's sinks, by name
//	POST   /api/v2/projects/{projectID}/audit_export/sinks                 create a project sink
//	GET    /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}       one of them
//	PUT    /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}       change one
//	DELETE /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}       delete one
//	POST   /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}/test  "Send test event"
//	GET    /api/v2/projects/{projectID}/audit_export/settings              whether project sinks are allowed, the ceilings
//
// The router gates every route on models.project_settings.edit resolved in
// the path project. The handler decodes the narrowed body of the
// administrator sink (a webhook in the elitea or the ocsf format, no
// signal switch, no projects filter) and maps the service's refusals; the
// service (auditexport.ProjectSinkService) refuses every write and test
// with project_sinks_disabled while the platform setting is off, refuses a
// value above a platform ceiling, and scopes every read to the project.
// A sink's name is its bare name: the stored prefix is neither shown nor
// accepted.
//
// A secret is write-only, as on the administrator routes: a view names the
// secrets that are set, never a value.
package projectauditexport

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The route patterns, relative to the /api/v2 group.
const (
	SinksPath    = "/projects/{projectID}/audit_export/sinks"
	SinkPath     = "/projects/{projectID}/audit_export/sinks/{sink_id}"
	SinkTestPath = "/projects/{projectID}/audit_export/sinks/{sink_id}/test"
	SettingsPath = "/projects/{projectID}/audit_export/settings"
)

// The codes the routes answer beside the service's own.
const (
	ErrStoreUnavailable = "sink_store_unavailable"
	ErrInvalidRequest   = "invalid_request"
	ErrInvalidProject   = "invalid_project_id"
)

// Sinks is *auditexport.ProjectSinkService.
type Sinks interface {
	List(ctx context.Context, projectID objectids.ProjectID) ([]auditexport.AdminSink, error)
	Get(ctx context.Context, projectID objectids.ProjectID, sinkID string) (auditexport.AdminSink, error)
	Create(ctx context.Context, projectID objectids.ProjectID, in auditexport.ProjectSinkInput, actor auditexport.SinkActor) (auditexport.AdminSink, error)
	Update(ctx context.Context, projectID objectids.ProjectID, sinkID string, patch auditexport.ProjectSinkPatch, actor auditexport.SinkActor) (auditexport.AdminSink, error)
	Delete(ctx context.Context, projectID objectids.ProjectID, sinkID string, actor auditexport.SinkActor, reason string) error
	Test(ctx context.Context, projectID objectids.ProjectID, sinkID string, actor auditexport.SinkActor) (auditexport.SinkTestResult, error)
	ProjectSettings(ctx context.Context) (auditexport.ProjectSinkSettingsView, error)
}

var _ Sinks = (*auditexport.ProjectSinkService)(nil)

// Handler serves the routes. A nil Sinks answers 503 sink_store_unavailable.
type Handler struct{ sinks Sinks }

// NewHandler builds the handler. A typed nil service is no service.
func NewHandler(sinks Sinks) *Handler {
	if s, ok := sinks.(*auditexport.ProjectSinkService); ok && s == nil {
		sinks = nil
	}
	return &Handler{sinks: sinks}
}

// maxBody bounds a body, secrets included.
const maxBody = 64 << 10

type secretStatus struct {
	Name      string     `json:"name"`
	Set       bool       `json:"set"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// filterView is a project sink's filter: no projects, the scope is the
// project.
type filterView struct {
	Sources     []string `json:"sources"`
	MinSeverity string   `json:"min_severity"`
	Categories  []string `json:"categories"`
	Types       []string `json:"types"`
}

// sinkView is what a read returns (v2.yaml ProjectAuditExportSink). It has
// no field that can hold a secret.
type sinkView struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Type           string         `json:"type"`
	Enabled        bool           `json:"enabled"`
	Target         string         `json:"target"`
	Format         string         `json:"format"`
	Framing        string         `json:"framing"`
	MaxBatchBytes  *int           `json:"max_batch_bytes"`
	AuthMode       string         `json:"auth_mode"`
	Options        map[string]any `json:"options"`
	IdentityMode   string         `json:"identity_mode"`
	Filter         filterView     `json:"filter"`
	ContentLevel   string         `json:"content_level"`
	Secrets        []secretStatus `json:"secrets"`
	SecretsSet     []string       `json:"secrets_set"`
	Delivery       string         `json:"delivery"`
	Health         string         `json:"health"`
	PausedReason   *string        `json:"paused_reason"`
	PausedSince    *time.Time     `json:"paused_since"`
	LastErrorClass *string        `json:"last_error_class"`
	LastErrorAt    *time.Time     `json:"last_error_at"`
	LastSuccessAt  *time.Time     `json:"last_success_at"`
	DeadLetters    int64          `json:"dead_letters"`
	Version        int64          `json:"version"`
	CreatedBy      *int64         `json:"created_by"`
	UpdatedBy      *int64         `json:"updated_by"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func toView(s auditexport.AdminSink) sinkView {
	view := sinkView{
		ID: s.ID, Name: s.Name, Type: s.Type, Enabled: s.Enabled, Target: s.Target, Format: s.Format,
		Framing: s.Framing, MaxBatchBytes: s.MaxBatchBytes, AuthMode: s.AuthMode, Options: s.Options,
		IdentityMode: s.IdentityMode,
		Filter: filterView{Sources: nonNil(s.Filter.Sources), MinSeverity: s.Filter.MinSeverity,
			Categories: nonNil(s.Filter.Categories), Types: nonNil(s.Filter.Types)},
		ContentLevel: s.Filter.ContentLevel, Secrets: []secretStatus{}, SecretsSet: []string{},
		Delivery: s.Delivery, Health: s.Health, PausedReason: s.PausedReason, PausedSince: utc(s.PausedSince),
		LastErrorClass: s.LastErrorClass, LastErrorAt: utc(s.LastErrorAt), LastSuccessAt: utc(s.LastSuccessAt),
		DeadLetters: s.DeadLetters, Version: s.Version, CreatedBy: s.CreatedBy, UpdatedBy: s.UpdatedBy,
		CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
	}
	if view.Options == nil {
		view.Options = map[string]any{}
	}
	if view.Health == "" {
		view.Health = auditexport.SinkHealthOK
	}
	for _, secret := range s.Secrets {
		view.Secrets = append(view.Secrets, secretStatus{Name: secret.Name, Set: secret.Set, UpdatedAt: secret.UpdatedAt})
		if secret.Set {
			view.SecretsSet = append(view.SecretsSet, secret.Name)
		}
	}
	return view
}

// secretsBody is the write-only secrets of a webhook sink.
type secretsBody struct {
	HMACKeys          *string `json:"hmac_keys"`
	StaticHeaders     *string `json:"static_headers"`
	PseudonymKey      *string `json:"pseudonym_key"`
	OAuthClientSecret *string `json:"oauth_client_secret"`
	OAuthClientKey    *string `json:"oauth_client_key"`
}

func (b *secretsBody) sealed() map[string]auditexport.SinkSecret {
	if b == nil {
		return nil
	}
	out := map[string]auditexport.SinkSecret{}
	for name, v := range map[string]*string{
		auditexport.SecretHMACKeys: b.HMACKeys, auditexport.SecretStaticHeaders: b.StaticHeaders,
		auditexport.SecretPseudonymKey: b.PseudonymKey, auditexport.SecretOAuthClientSecret: b.OAuthClientSecret,
		auditexport.SecretOAuthClientKey: b.OAuthClientKey,
	} {
		if v != nil {
			out[name] = auditexport.NewSinkSecret([]byte(*v))
		}
	}
	return out
}

// filterBody is the filter of a create: no projects field.
type filterBody struct {
	Sources     []string `json:"sources"`
	MinSeverity string   `json:"min_severity"`
	Categories  []string `json:"categories"`
	Types       []string `json:"types"`
}

func (f *filterBody) stored() *auditexport.StoredFilter {
	if f == nil {
		return nil
	}
	return &auditexport.StoredFilter{Sources: f.Sources, MinSeverity: f.MinSeverity, Categories: f.Categories, Types: f.Types}
}

// filterPatchBody is the filter of an update: an absent field is kept.
type filterPatchBody struct {
	Sources     *[]string `json:"sources"`
	MinSeverity *string   `json:"min_severity"`
	Categories  *[]string `json:"categories"`
	Types       *[]string `json:"types"`
}

func (f *filterPatchBody) patch() *auditexport.FilterPatch {
	if f == nil {
		return nil
	}
	return &auditexport.FilterPatch{Sources: f.Sources, MinSeverity: f.MinSeverity, Categories: f.Categories, Types: f.Types}
}

// createBody is v2.yaml ProjectAuditExportSinkCreate. An unknown field (a
// type other than webhook is refused by the service; signals_enabled and
// projects are no fields here) is refused by the decoder.
type createBody struct {
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Target        string         `json:"target"`
	Format        string         `json:"format"`
	Framing       string         `json:"framing"`
	MaxBatchBytes *int           `json:"max_batch_bytes"`
	AuthMode      string         `json:"auth_mode"`
	Options       map[string]any `json:"options"`
	Enabled       *bool          `json:"enabled"`
	Filter        *filterBody    `json:"filter"`
	ContentLevel  string         `json:"content_level"`
	IdentityMode  string         `json:"identity_mode"`
	Secrets       *secretsBody   `json:"secrets"`
	Reason        string         `json:"reason"`
}

// updateBody is v2.yaml ProjectAuditExportSinkUpdate.
type updateBody struct {
	Target       *string          `json:"target"`
	Format       *string          `json:"format"`
	Framing      *string          `json:"framing"`
	AuthMode     *string          `json:"auth_mode"`
	Options      *map[string]any  `json:"options"`
	Enabled      *bool            `json:"enabled"`
	Filter       *filterPatchBody `json:"filter"`
	ContentLevel *string          `json:"content_level"`
	IdentityMode *string          `json:"identity_mode"`
	Secrets      *secretsBody     `json:"secrets"`
	ClearSecrets []string         `json:"clear_secrets"`
	Reason       string           `json:"reason"`
}

type testView struct {
	SinkID      string    `json:"sink_id"`
	EventID     string    `json:"event_id"`
	Outcome     string    `json:"outcome"`
	Status      int       `json:"status"`
	Message     string    `json:"message"`
	DeliverySeq int64     `json:"delivery_seq"`
	TestedAt    time.Time `json:"tested_at"`
}

type settingsView struct {
	ProjectSinksEnabled bool   `json:"project_sinks_enabled"`
	IdentityCeiling     string `json:"identity_ceiling"`
	ContentCeiling      string `json:"content_ceiling"`
}

// List answers the project's sinks.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	sinks, err := h.sinks.List(r.Context(), objectids.ProjectIDFromInt64(projectID))
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	views := make([]sinkView, 0, len(sinks))
	for _, s := range sinks {
		views = append(views, toView(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sinks": views, "total": len(views)})
}

// Get answers one of the project's sinks.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	sink, err := h.sinks.Get(r.Context(), objectids.ProjectIDFromInt64(projectID), chi.URLParam(r, "sink_id"))
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toView(sink))
}

// Create creates a sink of the project.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	var body createBody
	if !decodeBody(w, r, &body, false) {
		return
	}
	sink, err := h.sinks.Create(r.Context(), objectids.ProjectIDFromInt64(projectID), auditexport.ProjectSinkInput{
		Name: body.Name, Type: body.Type, Target: body.Target, Format: body.Format, Framing: body.Framing,
		AuthMode: body.AuthMode, MaxBatchBytes: body.MaxBatchBytes, Options: body.Options, Enabled: body.Enabled,
		Filter: body.Filter.stored(), ContentLevel: body.ContentLevel, IdentityMode: body.IdentityMode,
		Secrets: body.Secrets.sealed(), Reason: body.Reason,
	}, actor(r))
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toView(sink))
}

// Update changes a sink of the project.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	var body updateBody
	if !decodeBody(w, r, &body, false) {
		return
	}
	sink, err := h.sinks.Update(r.Context(), objectids.ProjectIDFromInt64(projectID), chi.URLParam(r, "sink_id"), auditexport.ProjectSinkPatch{
		Target: body.Target, Format: body.Format, Framing: body.Framing, AuthMode: body.AuthMode, Options: body.Options,
		Enabled: body.Enabled, Filter: body.Filter.patch(), ContentLevel: body.ContentLevel,
		IdentityMode: body.IdentityMode, Secrets: body.Secrets.sealed(), ClearSecrets: body.ClearSecrets, Reason: body.Reason,
	}, actor(r))
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toView(sink))
}

// Delete deletes a sink of the project.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decodeBody(w, r, &body, true) {
		return
	}
	if err := h.sinks.Delete(r.Context(), objectids.ProjectIDFromInt64(projectID), chi.URLParam(r, "sink_id"), actor(r), body.Reason); err != nil {
		writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Test sends the test event to a sink of the project.
func (h *Handler) Test(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	result, err := h.sinks.Test(r.Context(), objectids.ProjectIDFromInt64(projectID), chi.URLParam(r, "sink_id"), actor(r))
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, testView{
		SinkID: result.SinkID, EventID: result.EventID, Outcome: result.Outcome, Status: result.Status,
		Message: result.Message, DeliverySeq: result.DeliverySeq, TestedAt: result.TestedAt,
	})
}

// Settings answers whether project sinks are allowed and the two ceilings.
func (h *Handler) Settings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.project(w, r); !ok {
		return
	}
	settings, err := h.sinks.ProjectSettings(r.Context())
	if err != nil {
		writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settingsView{
		ProjectSinksEnabled: settings.Enabled, IdentityCeiling: settings.IdentityCeiling, ContentCeiling: settings.ContentCeiling,
	})
}

// project answers the path project, or refuses.
func (h *Handler) project(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if h == nil || h.sinks == nil {
		writeError(w, http.StatusServiceUnavailable, ErrStoreUnavailable, "the export sink store is not available on this deployment")
		return 0, false
	}
	projectID, err := strconv.ParseInt(chi.URLParam(r, "projectID"), 10, 32)
	if err != nil || projectID <= 0 {
		writeError(w, http.StatusBadRequest, ErrInvalidProject, "invalid project id")
		return 0, false
	}
	return projectID, true
}

func actor(r *http.Request) auditexport.SinkActor {
	if principal, ok := auth.UserFromContext(r.Context()); ok {
		if id, resolved := principal.OwningUserID(); resolved && id > 0 {
			return auditexport.SinkActor{UserID: id}
		}
	}
	return auditexport.SinkActor{}
}

// decodeBody decodes one JSON object and nothing after it. An empty body
// is allowed only when optional.
func decodeBody(w http.ResponseWriter, r *http.Request, into any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(into)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err == nil {
		if err = dec.Decode(&struct{}{}); errors.Is(err, io.EOF) {
			return true
		}
	}
	// The decoder's text may quote a value of the body (a secret): it is
	// never returned or logged.
	writeError(w, http.StatusBadRequest, ErrInvalidRequest, "the request body is not a valid project export sink request")
	return false
}

// errorStatus is the HTTP status of a service refusal code.
var errorStatus = map[string]int{
	auditexport.SinkErrProjectSinksDisabled:      http.StatusForbidden,
	auditexport.SinkErrAboveIdentityCeiling:      http.StatusForbidden,
	auditexport.SinkErrAboveContentCeiling:       http.StatusForbidden,
	auditexport.SinkErrProjectSinkUnsupported:    http.StatusBadRequest,
	auditexport.SinkErrNoActor:                   http.StatusForbidden,
	auditexport.SinkErrNotFound:                  http.StatusNotFound,
	auditexport.SinkErrNameInvalid:               http.StatusBadRequest,
	auditexport.SinkErrNameTaken:                 http.StatusConflict,
	auditexport.SinkErrTypeImmutable:             http.StatusConflict,
	auditexport.SinkErrInvalidDefinition:         http.StatusBadRequest,
	auditexport.SinkErrTargetNotAllowed:          http.StatusForbidden,
	auditexport.SinkErrCredentialNotApproved:     http.StatusForbidden,
	auditexport.SinkErrFingerprintKeyUnavailable: http.StatusServiceUnavailable,
	auditexport.SinkErrSecretUnknown:             http.StatusBadRequest,
	auditexport.SinkErrSecretInvalid:             http.StatusBadRequest,
	auditexport.SinkErrSecretRequired:            http.StatusBadRequest,
	auditexport.SinkErrSecretKeyUnavailable:      http.StatusServiceUnavailable,
	auditexport.SinkErrInvalidIdentityMode:       http.StatusBadRequest,
	auditexport.SinkErrReidentifyForbidden:       http.StatusForbidden,
	auditexport.SinkErrReidentifyNeedsReason:     http.StatusBadRequest,
	auditexport.SinkErrReasonTooLong:             http.StatusBadRequest,
	auditexport.SinkErrTestRateLimited:           http.StatusTooManyRequests,
	auditexport.SinkErrTestUnavailable:           http.StatusConflict,
}

// writeServiceError maps the service's errors. A refusal's message names a
// field, a secret or a ceiling, never a value; any other error is logged
// and answered 503 with a fixed text.
func writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *auditexport.SinkError
	if errors.As(err, &refusal) {
		status, ok := errorStatus[refusal.Code]
		if !ok {
			status = http.StatusBadRequest
		}
		writeError(w, status, refusal.Code, refusal.Message)
		return
	}
	if auditexport.IsSinkBusy(err) {
		// Another delivery to the sink is in flight (or another request
		// waits for it): nothing changed, and the request can be repeated.
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, ErrStoreUnavailable, "another delivery to this export sink is in progress; try again shortly")
		return
	}
	slog.ErrorContext(r.Context(), "project audit export sinks: the request failed", "error", err)
	writeError(w, http.StatusServiceUnavailable, ErrStoreUnavailable, "the export sink store is unavailable")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": message, "code": code})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
