package runevidence

// The resolve routes of an evidence reference (ADR-0058 section 7, story
// E7.1b, issue 2682):
//
//	POST /api/v2/elitea_core/evidence_references/prompt_lib/{projectID}/resolve
//	    runs.evidence.read in the project (the router's gate); the signal
//	    must be of this project
//	POST /api/v2/admin/evidence_references/administration/resolve
//	    runs.evidence.read in the administration mode (the router's gate),
//	    and the caller may view the signal: security.signals.view, or
//	    security.signals.project.view in the signal's project
//
// The body is {reference, reason_code}; the reason code is required on the
// central route and optional on the project route, one of a fixed list
// (AccessReasonCodes), never free text: it goes into a chained audit event,
// which cannot be erased.
//
// A reference is a signed token (securitysignal.ReferenceCodec). Neither
// route takes a run id, a step id or a side from the request: everything
// read comes from the verified token, after the ledger row it names is read
// again and found to carry that very step and side. So a reader gets only
// the referenced side of the referenced step, never the run, and never a
// step of a run that has no signal.
//
// The order: verify the token, load the signal, check the partition and the
// caller's view of it, check the reason, read the content (its digest is
// checked), write the audit, raise the signal, answer. The audit is written
// before the answer and a read it cannot record is refused. Every refusal of
// the token or the signal answers the same 404 body, so a caller cannot tell
// which check failed.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The route patterns of the resolve routes, relative to their groups.
const (
	ProjectReferencePath = "/evidence_references/prompt_lib/{projectID}/resolve"
	CentralReferencePath = "/evidence_references/administration/resolve"
)

// The reason codes a reader states (v2.yaml AccessReasonCode, but for
// legal_hold, which names a hold and is taken by re-identification only).
const (
	ReasonIncidentInvestigation = "incident_investigation"
	ReasonUserReport            = "user_report"
	ReasonLegalRequest          = "legal_request"
	ReasonRoutineReview         = "routine_review"
	ReasonOther                 = "other"
)

// AccessReasonCodes lists the reason codes in the contract's order.
func AccessReasonCodes() []string {
	return []string{ReasonIncidentInvestigation, ReasonUserReport, ReasonLegalRequest, ReasonRoutineReview, ReasonOther}
}

func validReasonCode(code string) bool {
	for _, c := range AccessReasonCodes() {
		if c == code {
			return true
		}
	}
	return false
}

// referenceRefused is the one body of every refused reference.
const referenceRefused = "this evidence reference cannot be resolved"

// maxReferenceBody bounds the request body.
const maxReferenceBody = 4 << 10

// ReferenceStore is what the resolve routes need of the step records and
// the ledger. *ReferenceStores implements it.
type ReferenceStore interface {
	// Signal reads the ledger row id (securitysignal.ReadReferencedSignal).
	Signal(ctx context.Context, id int64) (securitysignal.ReferencedSignal, error)
	// Step reads one step of a run of a project.
	Step(ctx context.Context, projectID objectids.ProjectID, runID, stepID string) (runevidence.Record, error)
	// RecordReferenceRead writes the audit of one read, in one transaction.
	RecordReferenceRead(ctx context.Context, read repos.ReferenceRead) error
}

// SignalViewCheck answers whether the caller may view signals of projectID
// (0: the platform partition) on the central route.
type SignalViewCheck func(r *http.Request, projectID objectids.ProjectID) (bool, error)

// SignalView is the central route's view check, as the security signal read
// routes answer it: security.signals.view in the administration mode (any
// signal), or security.signals.project.view in the signal's own project. A
// platform signal (project 0) needs the central view.
func SignalView(central, project auth.PermissionResolver) SignalViewCheck {
	holdsCentral := apimw.HoldsPermissionIn(central, auth.PermissionModeAdministration, adminaccess.SecuritySignalsView)
	holdsProject := apimw.HoldsPermissionIn(project, auth.PermissionModeDefault, adminaccess.SecuritySignalsProjectView)
	return func(r *http.Request, projectID objectids.ProjectID) (bool, error) {
		if ok, err := holdsCentral(r, ""); err != nil || ok {
			return ok, err
		}
		if projectID <= 0 {
			return false, nil
		}
		return holdsProject(r, strconv.FormatInt(projectID.Int64(), 10))
	}
}

// SignalBuffer takes the access.evidence_read signal of a central read: the
// request-path buffer (securitysignal.Buffer), whose Offer never blocks and
// never fails the read.
type SignalBuffer interface {
	Offer(budget securitysignal.Budget, in securitysignal.Input) bool
}

// ReferenceHandler serves the two resolve routes.
type ReferenceHandler struct {
	store   ReferenceStore
	content runevidence.ContentStore
	keys    securitysignal.ReferenceKeySource
	view    SignalViewCheck
	signals SignalBuffer
	now     func() time.Time
}

// ReferenceConfig composes a ReferenceHandler.
type ReferenceConfig struct {
	Store   ReferenceStore
	Content runevidence.ContentStore
	// Keys verify the tokens; nil refuses every token.
	Keys securitysignal.ReferenceKeySource
	// View is the central route's signal view check; nil refuses every
	// central read.
	View SignalViewCheck
	// Signals takes the access.evidence_read signal; nil raises none.
	Signals SignalBuffer
	Now     func() time.Time
}

// NewReferenceHandler builds the handler. A nil store answers 503.
func NewReferenceHandler(cfg ReferenceConfig) *ReferenceHandler {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &ReferenceHandler{store: cfg.Store, content: cfg.Content, keys: cfg.Keys, view: cfg.View, signals: cfg.Signals, now: now}
}

// ReferenceRequest is the body of both routes.
type ReferenceRequest struct {
	Reference  string `json:"reference"`
	ReasonCode string `json:"reason_code,omitempty"`
}

// ReferenceContent is the answer: the referenced side of the referenced
// step, as GetContent answers it, and the signal it was resolved through.
type ReferenceContent struct {
	SignalEventID string `json:"signal_event_id"`
	Content
}

// ResolveProject resolves a reference of a signal of the path project.
func (h *ReferenceHandler) ResolveProject(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	projectID, err := strconv.ParseInt(chi.URLParam(r, "projectID"), 10, 32)
	if err != nil || projectID <= 0 {
		apierr.WriteStatus(w, http.StatusBadRequest, "the path's projectID is not a valid id")
		return
	}
	body, ok := readReferenceRequest(w, r)
	if !ok {
		return
	}
	if body.ReasonCode != "" && !validReasonCode(body.ReasonCode) {
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code is not one of the access reason codes")
		return
	}
	ref, signal, ok := h.resolve(w, r, body.Reference)
	if !ok {
		return
	}
	if signal.ProjectID != projectID {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return
	}
	h.serve(w, r, ref, signal, body.ReasonCode, false)
}

// ResolveCentral resolves a reference of any signal the caller may view,
// with a stated reason.
func (h *ReferenceHandler) ResolveCentral(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	body, ok := readReferenceRequest(w, r)
	if !ok {
		return
	}
	ref, signal, ok := h.resolve(w, r, body.Reference)
	if !ok {
		return
	}
	if !h.mayView(w, r, signal) {
		return
	}
	if !validReasonCode(body.ReasonCode) {
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code is required: one of the access reason codes")
		return
	}
	h.serve(w, r, ref, signal, body.ReasonCode, true)
}

func readReferenceRequest(w http.ResponseWriter, r *http.Request) (ReferenceRequest, bool) {
	var body ReferenceRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReferenceBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() || body.Reference == "" {
		apierr.WriteStatus(w, http.StatusBadRequest, "the body is {reference, reason_code}")
		return ReferenceRequest{}, false
	}
	return body, true
}

// resolve verifies the token and reads the signal it names; the signal must
// still be in the ledger and carry exactly the token's step and side. Every
// miss answers the same 404.
func (h *ReferenceHandler) resolve(w http.ResponseWriter, r *http.Request, token string) (securitysignal.EvidenceReference, securitysignal.ReferencedSignal, bool) {
	ref, err := securitysignal.ReferenceCodec{Keys: h.keys}.Verify(token, h.now())
	if err != nil {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return securitysignal.EvidenceReference{}, securitysignal.ReferencedSignal{}, false
	}
	signal, err := h.store.Signal(r.Context(), ref.SignalID)
	if errors.Is(err, securitysignal.ErrReferencedSignalNotFound) || (err == nil && !signal.Carries(ref)) {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return securitysignal.EvidenceReference{}, securitysignal.ReferencedSignal{}, false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "evidence reference: read the signal", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the reference")
		return securitysignal.EvidenceReference{}, securitysignal.ReferencedSignal{}, false
	}
	return ref, signal, true
}

// mayView checks the central caller's view of the signal: a signal the
// caller may not view answers the same 404 as a bad token.
func (h *ReferenceHandler) mayView(w http.ResponseWriter, r *http.Request, signal securitysignal.ReferencedSignal) bool {
	if h.view == nil {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return false
	}
	ok, err := h.view(r, objectids.ProjectIDFromInt64(signal.ProjectID))
	if err != nil {
		slog.ErrorContext(r.Context(), "evidence reference: check the signal view", "error", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the reference")
		return false
	}
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return false
	}
	return true
}

// serve reads the referenced side, audits the read and answers it, as
// GetContent does.
func (h *ReferenceHandler) serve(w http.ResponseWriter, r *http.Request, ref securitysignal.EvidenceReference, signal securitysignal.ReferencedSignal, reason string, central bool) {
	userID, ok := signedIn(w, r)
	if !ok {
		return
	}
	record, err := h.store.Step(r.Context(), objectids.ProjectIDFromInt64(signal.ProjectID), ref.RunID, ref.StepID.String())
	if errors.Is(err, repos.ErrRunNotFound) {
		apierr.WriteStatus(w, http.StatusNotFound, referenceRefused)
		return
	}
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	side := runevidence.Side(ref.Side)
	meta := record.Content(side)
	status := record.Status(side)
	answer := ReferenceContent{SignalEventID: signal.EventID, Content: Content{
		RunID: ref.RunID, StepID: record.StepID, Side: string(side), Status: string(status), Digest: hexOrNil(meta.Digest),
		MediaType: meta.MediaType, Truncated: meta.Truncated, Filtered: meta.Filtered,
	}}
	if status == runevidence.ContentExpired {
		answer.ExpiredAt, answer.Policy = record.ContentExpiredAt, stringOrNil(record.ContentExpiredPolicy)
	}
	if status != runevidence.ContentStored {
		writeJSON(w, http.StatusOK, answer)
		return
	}
	body, ok := h.readContent(w, r, ref, meta)
	if !ok {
		return
	}
	route := chi.RouteContext(r.Context()).RoutePattern()
	if err := h.store.RecordReferenceRead(r.Context(), repos.ReferenceRead{
		UserID: userID, ProjectID: signal.ProjectID, RunID: ref.RunID, StepID: record.StepID, Side: side,
		Route: route, SignalID: signal.ID, ReasonCode: reason, Central: central,
	}); err != nil {
		slog.ErrorContext(r.Context(), "evidence reference: read not audited, refusing it", "error", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the read could not be recorded in the audit trail")
		return
	}
	if central && h.signals != nil {
		// The caller is authenticated: the authenticated budget.
		h.signals.Offer(securitysignal.BudgetAuthenticated, securitysignal.EvidenceReadSignal(uuid.NewString(), h.now(), signal.ProjectID, userID, reason))
	}
	text, encoding := string(body), "utf-8"
	if !utf8.Valid(body) {
		text, encoding = base64.StdEncoding.EncodeToString(body), "base64"
	}
	answer.Content.Content, answer.Encoding = &text, &encoding
	writeJSON(w, http.StatusOK, answer)
}

func (h *ReferenceHandler) readContent(w http.ResponseWriter, r *http.Request, ref securitysignal.EvidenceReference, meta runevidence.ContentMeta) ([]byte, bool) {
	if h.content == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "step content storage is not configured")
		return nil, false
	}
	body, err := h.content.Get(r.Context(), meta.ObjectKey)
	if errors.Is(err, storage.ErrNotFound) {
		slog.ErrorContext(r.Context(), "evidence reference: stored step content is missing", "run_id", ref.RunID, "step_id", ref.StepID.String(), "side", ref.Side)
		apierr.WriteStatus(w, http.StatusConflict, "the step's content is missing from storage")
		return nil, false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "evidence reference: read step content", "run_id", ref.RunID, "error", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "could not read the step's content")
		return nil, false
	}
	if digest := sha256.Sum256(body); !bytes.Equal(digest[:], meta.Digest) {
		slog.ErrorContext(r.Context(), "evidence reference: stored step content does not match its digest", "run_id", ref.RunID, "step_id", ref.StepID.String(), "side", ref.Side)
		apierr.WriteStatus(w, http.StatusConflict, "the step's stored content does not match its recorded digest")
		return nil, false
	}
	return body, true
}

// ReferenceStores is the ReferenceStore of the router: the step records and
// the ledger.
type ReferenceStores struct {
	Steps  *repos.RunSteps
	Ledger securitysignal.Querier
}

// Signal implements ReferenceStore.
func (s ReferenceStores) Signal(ctx context.Context, id int64) (securitysignal.ReferencedSignal, error) {
	return securitysignal.ReadReferencedSignal(ctx, s.Ledger, id)
}

// Step implements ReferenceStore.
func (s ReferenceStores) Step(ctx context.Context, projectID objectids.ProjectID, runID, stepID string) (runevidence.Record, error) {
	return s.Steps.Step(ctx, projectID.Int64(), runID, stepID)
}

// RecordReferenceRead implements ReferenceStore.
func (s ReferenceStores) RecordReferenceRead(ctx context.Context, read repos.ReferenceRead) error {
	return s.Steps.RecordReferenceRead(ctx, read)
}
