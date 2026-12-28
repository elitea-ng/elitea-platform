package admin

// The administrator export sinks (ADR-0058 section 6 "Sink registry",
// story E4.3b, issue 2662).
//
//	GET    /console/audit_export/sinks                    every sink record, by name
//	POST   /console/audit_export/sinks                    create an administrator sink
//	GET    /console/audit_export/sinks/{sink_id}          one sink record
//	PUT    /console/audit_export/sinks/{sink_id}          change an administrator sink
//	DELETE /console/audit_export/sinks/{sink_id}          delete an administrator sink
//	POST   /console/audit_export/sinks/{sink_id}/test     "Send test event"
//	POST   /console/audit_export/sinks/{sink_id}/backfill re-send the history from a start
//	POST   /console/audit_export/sinks/{sink_id}/dead_letters/redrive
//	                                                    send the sink's dead letters again (E4.16)
//	GET    /console/audit_export/settings                 the operator switch, the default identity mode, the allowed hosts
//
// # The permission
//
// `security.export.manage` in the administration mode (the router gates
// every route; shared 0327 grants it to super_admin and admin). Every write
// is `deny` under a break-glass elevation (ADR-0058 decision 8 rule 7).
//
// # What a caller can and cannot see
//
// A secret is WRITE-ONLY. A view names the secrets that are set and when
// each changed, never a value, a header value or a ciphertext. The service
// refusals carry a stable code and a message that names a field or a
// secret, never a value. Every other error is logged and answered 503.
//
// # Fail closed
//
// Without the service every route answers 503 sink_store_unavailable.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The route patterns, relative to the /api/v2/console group.
const (
	AuditExportSinksPath        = "/audit_export/sinks"
	AuditExportSinkPath         = "/audit_export/sinks/{sink_id}"
	AuditExportSinkTestPath     = "/audit_export/sinks/{sink_id}/test"
	AuditExportSinkBackfillPath = "/audit_export/sinks/{sink_id}/backfill"
	AuditExportSinkRedrivePath  = "/audit_export/sinks/{sink_id}/dead_letters/redrive"
	AuditExportSettingsPath     = "/audit_export/settings"
)

// The codes the routes answer beside the service's own.
const (
	SinkErrStoreUnavailable = "sink_store_unavailable"
	SinkErrInvalidRequest   = "invalid_request"
)

// AuditExportSinks is what the routes need of the sink, backfill and test
// services (auditexport).
type AuditExportSinks interface {
	List(ctx context.Context) ([]auditexport.AdminSink, error)
	Get(ctx context.Context, sinkID string) (auditexport.AdminSink, error)
	Create(ctx context.Context, in auditexport.SinkInput, actor auditexport.SinkActor) (auditexport.AdminSink, error)
	Update(ctx context.Context, sinkID string, patch auditexport.SinkPatch, actor auditexport.SinkActor) (auditexport.AdminSink, error)
	Delete(ctx context.Context, sinkID string, actor auditexport.SinkActor, reason string) error
	Test(ctx context.Context, sinkID string, actor auditexport.SinkActor) (auditexport.SinkTestResult, error)
	Backfill(ctx context.Context, sinkID string, from time.Time, reason string, actor auditexport.SinkActor) (auditexport.BackfillResult, error)
	Redrive(ctx context.Context, sinkID string, from, to *time.Time, actor auditexport.SinkActor) (auditexport.RedriveResult, error)
	Settings(ctx context.Context) (auditexport.SinkSettings, error)
}

// AuditExportSinkServices joins the three services behind the routes.
type AuditExportSinkServices struct {
	Sinks     *auditexport.SinkService
	Backfills *auditexport.BackfillService
	Tester    *auditexport.SinkTester
	// Redrives marks dead letters for a re-drive (E4.16).
	Redrives *auditexport.RedriveService
	// MaxAge is the backfill bound the settings show (nil: the
	// environment's).
	MaxAge func() (time.Duration, error)
}

// List implements AuditExportSinks.
func (s AuditExportSinkServices) List(ctx context.Context) ([]auditexport.AdminSink, error) {
	return s.Sinks.List(ctx)
}

// Get implements AuditExportSinks.
func (s AuditExportSinkServices) Get(ctx context.Context, id string) (auditexport.AdminSink, error) {
	return s.Sinks.Get(ctx, id)
}

// Create implements AuditExportSinks.
func (s AuditExportSinkServices) Create(ctx context.Context, in auditexport.SinkInput, actor auditexport.SinkActor) (auditexport.AdminSink, error) {
	return s.Sinks.Create(ctx, in, actor)
}

// Update implements AuditExportSinks.
func (s AuditExportSinkServices) Update(ctx context.Context, id string, patch auditexport.SinkPatch, actor auditexport.SinkActor) (auditexport.AdminSink, error) {
	return s.Sinks.Update(ctx, id, patch, actor)
}

// Delete implements AuditExportSinks.
func (s AuditExportSinkServices) Delete(ctx context.Context, id string, actor auditexport.SinkActor, reason string) error {
	return s.Sinks.Delete(ctx, id, actor, reason)
}

// Test implements AuditExportSinks.
func (s AuditExportSinkServices) Test(ctx context.Context, id string, actor auditexport.SinkActor) (auditexport.SinkTestResult, error) {
	return s.Tester.Test(ctx, id, actor)
}

// Backfill implements AuditExportSinks.
func (s AuditExportSinkServices) Backfill(ctx context.Context, id string, from time.Time, reason string, actor auditexport.SinkActor) (auditexport.BackfillResult, error) {
	return s.Backfills.RequestBackfill(ctx, id, from, reason, actor)
}

// Redrive implements AuditExportSinks.
func (s AuditExportSinkServices) Redrive(ctx context.Context, id string, from, to *time.Time, actor auditexport.SinkActor) (auditexport.RedriveResult, error) {
	return s.Redrives.RequestRedrive(ctx, id, from, to, actor)
}

// Settings implements AuditExportSinks.
func (s AuditExportSinkServices) Settings(ctx context.Context) (auditexport.SinkSettings, error) {
	return s.Sinks.Settings(ctx, s.MaxAge)
}

// WithAuditExportSinks supplies the sink services. Without them (or with
// any of the four nil) every route answers 503.
func WithAuditExportSinks(sinks AuditExportSinks) Option {
	return func(h *Handler) {
		if s, ok := sinks.(AuditExportSinkServices); ok && (s.Sinks == nil || s.Backfills == nil || s.Tester == nil || s.Redrives == nil) {
			return
		}
		h.auditSinks = sinks
	}
}

// auditSinkSecretStatus is one secret of a view: its name and whether it is
// set, never a value.
type auditSinkSecretStatus struct {
	Name      string     `json:"name"`
	Set       bool       `json:"set"`
	UpdatedAt *time.Time `json:"updated_at"`
}

type auditSinkFilter struct {
	Sources     []string              `json:"sources"`
	MinSeverity string                `json:"min_severity"`
	Categories  []string              `json:"categories"`
	Projects    []objectids.ProjectID `json:"projects"`
	Types       []string              `json:"types"`
}

// auditSinkBacklog is a sink's lag and backlog on one stream
// (v2.yaml AuditExportSinkBacklog).
type auditSinkBacklog struct {
	Stream     string `json:"stream"`
	Backlog    int64  `json:"backlog"`
	LagSeconds int64  `json:"lag_seconds"`
}

// auditSinkView is what a read returns (v2.yaml AuditExportSink). It has no
// field that can hold a secret.
type auditSinkView struct {
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Type           string                  `json:"type"`
	Origin         string                  `json:"origin"`
	Enabled        bool                    `json:"enabled"`
	Target         string                  `json:"target"`
	Format         string                  `json:"format"`
	Framing        string                  `json:"framing"`
	MaxBatchBytes  *int                    `json:"max_batch_bytes"`
	AuthMode       string                  `json:"auth_mode"`
	Options        map[string]any          `json:"options"`
	IdentityMode   string                  `json:"identity_mode"`
	PseudonymKeyID string                  `json:"pseudonym_key_id"`
	Filter         auditSinkFilter         `json:"filter"`
	ContentLevel   string                  `json:"content_level"`
	SignalsEnabled *bool                   `json:"signals_enabled"`
	Secrets        []auditSinkSecretStatus `json:"secrets"`
	SecretsSet     []string                `json:"secrets_set"`
	Delivery       string                  `json:"delivery"`
	Health         string                  `json:"health"`
	PausedReason   *string                 `json:"paused_reason"`
	PausedSince    *time.Time              `json:"paused_since"`
	LastErrorClass *string                 `json:"last_error_class"`
	LastErrorAt    *time.Time              `json:"last_error_at"`
	LastSuccessAt  *time.Time              `json:"last_success_at"`
	DeadLetters    int64                   `json:"dead_letters"`
	Redriving      int64                   `json:"dead_letters_redriving"`
	// Backlog and LagSeconds (issue 3634): null while the sink has no
	// position; BacklogStreams is the detail per stream.
	Backlog        *int64             `json:"backlog"`
	LagSeconds     *int64             `json:"lag_seconds"`
	BacklogStreams []auditSinkBacklog `json:"backlog_streams"`
	Version        int64              `json:"version"`
	CreatedBy      *objectids.UserID  `json:"created_by"`
	UpdatedBy      *objectids.UserID  `json:"updated_by"`
	CreatedAt      time.Time          `json:"created_at"`
	UpdatedAt      time.Time          `json:"updated_at"`
}

func auditSinkToView(s auditexport.AdminSink) auditSinkView {
	view := auditSinkView{
		ID: s.ID, Name: s.Name, Type: s.Type, Origin: s.Origin, Enabled: s.Enabled, Target: s.Target,
		Format: s.Format, Framing: s.Framing, MaxBatchBytes: s.MaxBatchBytes, AuthMode: s.AuthMode,
		Options: s.Options, IdentityMode: s.IdentityMode, PseudonymKeyID: s.PseudonymKeyID,
		Filter: auditSinkFilter{
			Sources: nonNilStrings(s.Filter.Sources), MinSeverity: s.Filter.MinSeverity,
			Categories: nonNilStrings(s.Filter.Categories), Projects: nonNilProjects(s.Filter.Projects),
			Types: nonNilStrings(s.Filter.Types),
		},
		ContentLevel: s.Filter.ContentLevel, SignalsEnabled: s.SignalsEnabled,
		Secrets: []auditSinkSecretStatus{}, SecretsSet: []string{}, Delivery: s.Delivery, Version: s.Version,
		Health: s.Health, PausedReason: s.PausedReason, PausedSince: utcPtr(s.PausedSince),
		LastErrorClass: s.LastErrorClass, LastErrorAt: utcPtr(s.LastErrorAt), LastSuccessAt: utcPtr(s.LastSuccessAt),
		DeadLetters: s.DeadLetters, Redriving: s.Redriving,
		Backlog: s.Backlog, LagSeconds: s.LagSeconds, BacklogStreams: []auditSinkBacklog{},
		CreatedBy: s.CreatedBy, UpdatedBy: s.UpdatedBy, CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
	}
	if view.Options == nil {
		view.Options = map[string]any{}
	}
	for _, b := range s.BacklogStreams {
		view.BacklogStreams = append(view.BacklogStreams, auditSinkBacklog{Stream: b.Stream, Backlog: b.Backlog, LagSeconds: b.LagSeconds})
	}
	if view.Health == "" {
		view.Health = auditexport.SinkHealthOK
	}
	for _, secret := range s.Secrets {
		view.Secrets = append(view.Secrets, auditSinkSecretStatus{Name: secret.Name, Set: secret.Set, UpdatedAt: secret.UpdatedAt})
		if secret.Set {
			view.SecretsSet = append(view.SecretsSet, secret.Name)
		}
	}
	return view
}

// auditSinkSecrets is the write-only secrets object of a body.
type auditSinkSecrets struct {
	HMACKeys      *string `json:"hmac_keys"`
	StaticHeaders *string `json:"static_headers"`
	OTLPHeaders   *string `json:"otlp_headers"`
	PseudonymKey  *string `json:"pseudonym_key"`
	HECToken      *string `json:"hec_token"`
	// OAuth2 client credentials (E4.14) and the syslog client certificate
	// (E4.5).
	OAuthClientSecret *string `json:"oauth_client_secret"`
	OAuthClientKey    *string `json:"oauth_client_key"`
	ClientKey         *string `json:"client_key"`
}

func (b *auditSinkSecrets) sealed() map[string]auditexport.SinkSecret {
	if b == nil {
		return nil
	}
	out := map[string]auditexport.SinkSecret{}
	for name, v := range map[string]*string{
		auditexport.SecretHMACKeys: b.HMACKeys, auditexport.SecretStaticHeaders: b.StaticHeaders,
		auditexport.SecretOTLPHeaders: b.OTLPHeaders, auditexport.SecretPseudonymKey: b.PseudonymKey,
		auditexport.SecretHECToken: b.HECToken, auditexport.SecretOAuthClientSecret: b.OAuthClientSecret,
		auditexport.SecretOAuthClientKey: b.OAuthClientKey, auditexport.SecretClientKey: b.ClientKey,
	} {
		if v != nil {
			out[name] = auditexport.NewSinkSecret([]byte(*v))
		}
	}
	return out
}

func (f *auditSinkFilter) stored() *auditexport.StoredFilter {
	if f == nil {
		return nil
	}
	return &auditexport.StoredFilter{Sources: f.Sources, MinSeverity: f.MinSeverity, Categories: f.Categories,
		Projects: f.Projects, Types: f.Types}
}

type auditSinkCreateBody struct {
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	Target         string            `json:"target"`
	Format         string            `json:"format"`
	Framing        string            `json:"framing"`
	MaxBatchBytes  *int              `json:"max_batch_bytes"`
	AuthMode       string            `json:"auth_mode"`
	Options        map[string]any    `json:"options"`
	Enabled        *bool             `json:"enabled"`
	Filter         *auditSinkFilter  `json:"filter"`
	ContentLevel   string            `json:"content_level"`
	SignalsEnabled *bool             `json:"signals_enabled"`
	IdentityMode   string            `json:"identity_mode"`
	Secrets        *auditSinkSecrets `json:"secrets"`
	Reason         string            `json:"reason"`
}

type auditSinkUpdateBody struct {
	Target         *string               `json:"target"`
	Format         *string               `json:"format"`
	Framing        *string               `json:"framing"`
	AuthMode       *string               `json:"auth_mode"`
	Options        *map[string]any       `json:"options"`
	Enabled        *bool                 `json:"enabled"`
	Filter         *auditSinkFilterPatch `json:"filter"`
	ContentLevel   *string               `json:"content_level"`
	SignalsEnabled *bool                 `json:"signals_enabled"`
	IdentityMode   *string               `json:"identity_mode"`
	Secrets        *auditSinkSecrets     `json:"secrets"`
	ClearSecrets   []string              `json:"clear_secrets"`
	Reason         string                `json:"reason"`
}

// auditSinkFilterPatch is the filter of an update: an absent field is left
// as it is (FilterPatch).
type auditSinkFilterPatch struct {
	Sources     *[]string              `json:"sources"`
	MinSeverity *string                `json:"min_severity"`
	Categories  *[]string              `json:"categories"`
	Projects    *[]objectids.ProjectID `json:"projects"`
	Types       *[]string              `json:"types"`
}

func (f *auditSinkFilterPatch) patch() *auditexport.FilterPatch {
	if f == nil {
		return nil
	}
	return &auditexport.FilterPatch{Sources: f.Sources, MinSeverity: f.MinSeverity, Categories: f.Categories,
		Projects: f.Projects, Types: f.Types}
}

type auditSinkBackfillBody struct {
	From   *time.Time `json:"from"`
	Reason string     `json:"reason"`
}

type auditSinkBackfillView struct {
	SinkID    string    `json:"sink_id"`
	From      time.Time `json:"from"`
	Positions int64     `json:"positions"`
}

type auditSinkRedriveBody struct {
	From *time.Time `json:"from"`
	To   *time.Time `json:"to"`
}

type auditSinkRedriveView struct {
	SinkID   string     `json:"sink_id"`
	From     *time.Time `json:"from"`
	To       *time.Time `json:"to"`
	Marked   int64      `json:"marked"`
	Unserved int64      `json:"unserved"`
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

type auditSinkTestView struct {
	SinkID      string    `json:"sink_id"`
	EventID     string    `json:"event_id"`
	Outcome     string    `json:"outcome"`
	Status      int       `json:"status"`
	Message     string    `json:"message"`
	DeliverySeq int64     `json:"delivery_seq"`
	TestedAt    time.Time `json:"tested_at"`
}

type auditSinkSettingsView struct {
	AdministratorSinksEnabled bool     `json:"administrator_sinks_enabled"`
	DeploymentIdentityMode    string   `json:"deployment_identity_mode"`
	AllowedTargetHosts        []string `json:"allowed_target_hosts"`
	BackfillMaxAgeSeconds     int64    `json:"backfill_max_age_seconds"`
}

// maxAuditSinkBody bounds a sink body: secrets included (a key document of
// a few keys, four headers).
const maxAuditSinkBody = 64 << 10

func writeSinkError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": message, "code": code})
}

func (h *Handler) auditSinksReady(w http.ResponseWriter) bool {
	if h.auditSinks != nil {
		return true
	}
	writeSinkError(w, http.StatusServiceUnavailable, SinkErrStoreUnavailable, "the export sink store is not available on this deployment")
	return false
}

func sinkActor(r *http.Request) auditexport.SinkActor {
	if principal, ok := auth.UserFromContext(r.Context()); ok {
		if id, resolved := principal.OwningUserID(); resolved && id.Valid() {
			return auditexport.SinkActor{UserID: id}
		}
	}
	return auditexport.SinkActor{}
}

// decodeSinkBody decodes one JSON object and nothing after it. An empty
// body is allowed only when optional.
func decodeSinkBody(w http.ResponseWriter, r *http.Request, into any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAuditSinkBody))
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
	writeSinkError(w, http.StatusBadRequest, SinkErrInvalidRequest, "the request body is not a valid export sink request")
	return false
}

// sinkErrorStatus is the HTTP status of a service refusal code.
var sinkErrorStatus = map[string]int{
	auditexport.SinkErrAdministratorSinksDisabled: http.StatusForbidden,
	auditexport.SinkErrNoActor:                    http.StatusForbidden,
	auditexport.SinkErrNotFound:                   http.StatusNotFound,
	auditexport.SinkErrNotAdministrator:           http.StatusForbidden,
	auditexport.SinkErrNameInvalid:                http.StatusBadRequest,
	auditexport.SinkErrNameTaken:                  http.StatusConflict,
	auditexport.SinkErrTypeImmutable:              http.StatusConflict,
	auditexport.SinkErrInvalidDefinition:          http.StatusBadRequest,
	auditexport.SinkErrTargetNotAllowed:           http.StatusForbidden,
	auditexport.SinkErrCredentialNotApproved:      http.StatusForbidden,
	auditexport.SinkErrFingerprintKeyUnavailable:  http.StatusServiceUnavailable,
	auditexport.SinkErrSecretUnknown:              http.StatusBadRequest,
	auditexport.SinkErrSecretInvalid:              http.StatusBadRequest,
	auditexport.SinkErrSecretRequired:             http.StatusBadRequest,
	auditexport.SinkErrSecretKeyUnavailable:       http.StatusServiceUnavailable,
	auditexport.SinkErrInvalidIdentityMode:        http.StatusBadRequest,
	auditexport.SinkErrReidentifyForbidden:        http.StatusForbidden,
	auditexport.SinkErrReidentifyNeedsReason:      http.StatusBadRequest,
	auditexport.SinkErrReasonTooLong:              http.StatusBadRequest,
	auditexport.SinkErrTestRateLimited:            http.StatusTooManyRequests,
	auditexport.SinkErrTestUnavailable:            http.StatusConflict,
}

// backfillErrorStatus is the HTTP status of a backfill refusal code.
var backfillErrorStatus = map[string]int{
	auditexport.BackfillReasonRequired: http.StatusBadRequest,
	auditexport.BackfillReasonTooLong:  http.StatusBadRequest,
	auditexport.BackfillTooOld:         http.StatusBadRequest,
	auditexport.BackfillInFuture:       http.StatusBadRequest,
	auditexport.BackfillNoActor:        http.StatusForbidden,
	auditexport.BackfillSinkNotFound:   http.StatusNotFound,
	auditexport.BackfillNotStarted:     http.StatusConflict,
	auditexport.RedriveSinkNotFound:    http.StatusNotFound,
	auditexport.RedriveBadRange:        http.StatusBadRequest,
	auditexport.RedriveNoActor:         http.StatusForbidden,
	auditexport.RedriveSinkDisabled:    http.StatusConflict,
}

// writeAuditSinkError maps the services' errors to answers. A refusal's
// message names a field or a secret, never a value; any other error is
// logged and answered 503 with a fixed text.
func writeAuditSinkError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *auditexport.SinkError
	if errors.As(err, &refusal) {
		status, ok := sinkErrorStatus[refusal.Code]
		if !ok {
			status = http.StatusBadRequest
		}
		writeSinkError(w, status, refusal.Code, refusal.Message)
		return
	}
	var backfill *auditexport.BackfillError
	if errors.As(err, &backfill) {
		status, ok := backfillErrorStatus[backfill.Code]
		if !ok {
			status = http.StatusBadRequest
		}
		writeSinkError(w, status, backfill.Code, backfill.Message)
		return
	}
	if auditexport.IsSinkBusy(err) {
		// Another delivery to the sink is in flight (or another request
		// waits for it): nothing changed, and the request can be repeated.
		w.Header().Set("Retry-After", "30")
		writeSinkError(w, http.StatusServiceUnavailable, SinkErrStoreUnavailable, "another delivery to this export sink is in progress; try again shortly")
		return
	}
	slog.ErrorContext(r.Context(), "audit export sinks: the request failed", "error", err)
	writeSinkError(w, http.StatusServiceUnavailable, SinkErrStoreUnavailable, "the export sink store is unavailable")
}

// AuditExportSinksList answers `GET /console/audit_export/sinks`.
func (h *Handler) AuditExportSinksList(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	sinks, err := h.auditSinks.List(r.Context())
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	views := make([]auditSinkView, 0, len(sinks))
	for _, s := range sinks {
		views = append(views, auditSinkToView(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sinks": views, "total": len(views)})
}

// AuditExportSinkGet answers `GET /console/audit_export/sinks/{sink_id}`.
func (h *Handler) AuditExportSinkGet(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	sink, err := h.auditSinks.Get(r.Context(), chi.URLParam(r, "sink_id"))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkToView(sink))
}

// AuditExportSinkCreate answers `POST /console/audit_export/sinks`.
func (h *Handler) AuditExportSinkCreate(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	var body auditSinkCreateBody
	if !decodeSinkBody(w, r, &body, false) {
		return
	}
	sink, err := h.auditSinks.Create(r.Context(), auditexport.SinkInput{
		Name: body.Name, Type: body.Type, Target: body.Target, Format: body.Format, Framing: body.Framing,
		AuthMode: body.AuthMode, MaxBatchBytes: body.MaxBatchBytes, Options: body.Options, Enabled: body.Enabled,
		Filter: body.Filter.stored(), ContentLevel: body.ContentLevel, SignalsEnabled: body.SignalsEnabled,
		IdentityMode: body.IdentityMode, Secrets: body.Secrets.sealed(), Reason: body.Reason,
	}, sinkActor(r))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, auditSinkToView(sink))
}

// AuditExportSinkUpdate answers `PUT /console/audit_export/sinks/{sink_id}`.
func (h *Handler) AuditExportSinkUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	var body auditSinkUpdateBody
	if !decodeSinkBody(w, r, &body, false) {
		return
	}
	sink, err := h.auditSinks.Update(r.Context(), chi.URLParam(r, "sink_id"), auditexport.SinkPatch{
		Target: body.Target, Format: body.Format, Framing: body.Framing, AuthMode: body.AuthMode, Options: body.Options,
		Enabled: body.Enabled, Filter: body.Filter.patch(), ContentLevel: body.ContentLevel,
		SignalsEnabled: body.SignalsEnabled, IdentityMode: body.IdentityMode,
		Secrets: body.Secrets.sealed(), ClearSecrets: body.ClearSecrets, Reason: body.Reason,
	}, sinkActor(r))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkToView(sink))
}

// AuditExportSinkDelete answers `DELETE /console/audit_export/sinks/{sink_id}`.
func (h *Handler) AuditExportSinkDelete(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decodeSinkBody(w, r, &body, true) {
		return
	}
	if err := h.auditSinks.Delete(r.Context(), chi.URLParam(r, "sink_id"), sinkActor(r), body.Reason); err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AuditExportSinkTest answers `POST /console/audit_export/sinks/{sink_id}/test`.
func (h *Handler) AuditExportSinkTest(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	result, err := h.auditSinks.Test(r.Context(), chi.URLParam(r, "sink_id"), sinkActor(r))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkTestView{
		SinkID: result.SinkID, EventID: result.EventID, Outcome: result.Outcome, Status: result.Status,
		Message: result.Message, DeliverySeq: result.DeliverySeq, TestedAt: result.TestedAt,
	})
}

// AuditExportSinkBackfill answers `POST /console/audit_export/sinks/{sink_id}/backfill`.
func (h *Handler) AuditExportSinkBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	var body auditSinkBackfillBody
	if !decodeSinkBody(w, r, &body, false) {
		return
	}
	if body.From == nil {
		writeSinkError(w, http.StatusBadRequest, SinkErrInvalidRequest, "from is required")
		return
	}
	result, err := h.auditSinks.Backfill(r.Context(), chi.URLParam(r, "sink_id"), *body.From, body.Reason, sinkActor(r))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkBackfillView{SinkID: result.Sink.ID, From: result.From.UTC(), Positions: result.Positions})
}

// AuditExportSinkRedrive answers
// `POST /console/audit_export/sinks/{sink_id}/dead_letters/redrive`: every
// dead letter of the sink, or those dead-lettered in [from, to).
func (h *Handler) AuditExportSinkRedrive(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	var body auditSinkRedriveBody
	if !decodeSinkBody(w, r, &body, true) {
		return
	}
	result, err := h.auditSinks.Redrive(r.Context(), chi.URLParam(r, "sink_id"), body.From, body.To, sinkActor(r))
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkRedriveView{SinkID: result.SinkID, From: utcPtr(result.From), To: utcPtr(result.To), Marked: result.Marked, Unserved: result.Unserved})
}

// AuditExportSinkSettings answers `GET /console/audit_export/settings`.
func (h *Handler) AuditExportSinkSettings(w http.ResponseWriter, r *http.Request) {
	if !h.auditSinksReady(w) {
		return
	}
	settings, err := h.auditSinks.Settings(r.Context())
	if err != nil {
		writeAuditSinkError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditSinkSettingsView{
		AdministratorSinksEnabled: settings.AdministratorSinksEnabled, DeploymentIdentityMode: settings.DeploymentIdentityMode,
		AllowedTargetHosts: nonNilStrings(settings.AllowedTargetHosts), BackfillMaxAgeSeconds: int64(settings.BackfillMaxAge / time.Second),
	})
}
