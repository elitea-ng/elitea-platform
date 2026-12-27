// Package auditchain serves the administration of the audit export chains
// (ADR-0058 section 6 "Export sinks", re-anchor; story E4.15a, issue 2571):
//
//	GET  /api/v2/console/audit_export/chain_state
//	    the open and re-anchored chain breaks, and unverifiable positions
//	POST /api/v2/console/audit_export/chain_reanchor
//	    acknowledge the open break of one stream partition at a position
//	    between the break and the chain head, with a stated reason
//
// Both sit behind central security.signals.manage in the administration
// mode; the router applies the gate, and the re-anchor has an elevation
// action entry that denies it to an elevation (administration_surface.txt).
// A re-anchor stops the export marking the events after the acknowledged
// position, so it is a detection-weakening change: the service raises
// platform.control_disabled (change chain_reanchored) in its transaction.
// The request has one admin audit row, written by the audit middleware; the
// service annotates it with the re-anchor and the stated reason. The route
// answers the written link.
package auditchain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The route patterns, relative to the /api/v2/console group.
const (
	StatePath    = "/audit_export/chain_state"
	ReanchorPath = "/audit_export/chain_reanchor"
)

// Service is what the routes need of auditexport.ReanchorService.
type Service interface {
	Reanchor(ctx context.Context, req auditexport.ReanchorRequest) (auditexport.ChainLinkRecord, error)
	ChainState(ctx context.Context) ([]auditexport.ChainBreak, error)
}

// Handler serves both routes. A nil Handler, or one without a service,
// answers 503.
type Handler struct{ service Service }

// NewHandler builds the handler.
func NewHandler(service Service) *Handler {
	if s, ok := service.(*auditexport.ReanchorService); ok && s == nil {
		service = nil
	}
	return &Handler{service: service}
}

// maxBodyBytes bounds a re-anchor request.
const maxBodyBytes = 8 << 10

// ReanchorBody is the request of POST chain_reanchor.
type ReanchorBody struct {
	Stream               string `json:"stream"`
	Partition            string `json:"partition"`
	AcknowledgedEpoch    int64  `json:"acknowledged_epoch,omitempty"`
	AcknowledgedSequence int64  `json:"acknowledged_at_sequence"`
	Reason               string `json:"reason"`
}

// Link is the answer of a re-anchor (v2.yaml AuditExportChainLink).
type Link struct {
	ID                     int64     `json:"id"`
	Stream                 string    `json:"stream"`
	Partition              string    `json:"partition"`
	SinceEpoch             int64     `json:"since_epoch"`
	BreakSequence          int64     `json:"break_sequence"`
	AcknowledgedAtEpoch    int64     `json:"acknowledged_at_epoch"`
	AcknowledgedAtSequence int64     `json:"acknowledged_at_sequence"`
	KeyID                  string    `json:"key_id"`
	CreatedAt              time.Time `json:"created_at"`
}

// Break is one row of the chain state (v2.yaml AuditExportChainBreak).
type Break struct {
	Stream                 string    `json:"stream"`
	Partition              string    `json:"partition"`
	Status                 string    `json:"status"`
	SinceEpoch             int64     `json:"since_epoch"`
	BrokenSinceSequence    int64     `json:"broken_since_sequence"`
	DetectedAt             time.Time `json:"detected_at"`
	Reason                 string    `json:"reason"`
	AcknowledgedAtEpoch    *int64    `json:"acknowledged_at_epoch"`
	AcknowledgedAtSequence *int64    `json:"acknowledged_at_sequence"`
	LinkID                 *int64    `json:"link_id"`
}

// StateList is the answer of GET chain_state.
type StateList struct {
	Breaks []Break `json:"breaks"`
}

func (h *Handler) ready(w http.ResponseWriter) bool {
	if h == nil || h.service == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the audit export chain administration is not available on this deployment")
		return false
	}
	return true
}

// State answers GET chain_state.
func (h *Handler) State(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	rows, err := h.service.ChainState(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "audit chain: the chain state was not read", "error", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the chain state could not be read")
		return
	}
	out := StateList{Breaks: make([]Break, 0, len(rows))}
	for _, b := range rows {
		out.Breaks = append(out.Breaks, Break{
			Stream: b.Stream, Partition: b.Partition, Status: b.Status, SinceEpoch: b.SinceEpoch,
			BrokenSinceSequence: b.BrokenSinceSequence, DetectedAt: b.DetectedAt, Reason: b.Reason,
			AcknowledgedAtEpoch: b.AcknowledgedAtEpoch, AcknowledgedAtSequence: b.AcknowledgedAtSequence, LinkID: b.LinkID,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// Reanchor answers POST chain_reanchor.
func (h *Handler) Reanchor(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	actor := actorID(r)
	if !actor.Valid() {
		apierr.WriteStatus(w, http.StatusForbidden, "a re-anchor needs a signed-in user")
		return
	}
	var body ReanchorBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "the request body is not a valid re-anchor")
		return
	}
	// One JSON object and nothing after it: a second value or trailing
	// bytes make the body malformed, not ignorable.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		apierr.WriteStatus(w, http.StatusBadRequest, "the request body is not a valid re-anchor")
		return
	}
	link, err := h.service.Reanchor(r.Context(), auditexport.ReanchorRequest{
		Stream: body.Stream, Partition: body.Partition, AcknowledgedEpoch: body.AcknowledgedEpoch,
		AcknowledgedSequence: body.AcknowledgedSequence, Reason: body.Reason, ActorUserID: actor,
	})
	if err != nil {
		writeReanchorError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, Link{
		ID: link.ID, Stream: link.Stream, Partition: link.Partition, SinceEpoch: link.SinceEpoch,
		BreakSequence: link.BreakSequence, AcknowledgedAtEpoch: link.AcknowledgedAtEpoch,
		AcknowledgedAtSequence: link.AcknowledgedAtSequence, KeyID: link.KeyID, CreatedAt: link.CreatedAt,
	})
}

func writeReanchorError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auditexport.ErrReanchorReasonRequired),
		errors.Is(err, auditexport.ErrReanchorReasonTooLong),
		errors.Is(err, auditexport.ErrReanchorUnknownStream),
		errors.Is(err, auditexport.ErrReanchorOutOfRange):
		apierr.WriteStatus(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, auditexport.ErrReanchorNoActor):
		apierr.WriteStatus(w, http.StatusForbidden, err.Error())
	case errors.Is(err, auditexport.ErrReanchorNoOpenBreak):
		apierr.WriteStatus(w, http.StatusConflict, err.Error())
	case errors.Is(err, auditexport.ErrReanchorKeyMissing):
		apierr.WriteStatus(w, http.StatusServiceUnavailable, err.Error())
	default:
		slog.ErrorContext(r.Context(), "audit chain: the re-anchor failed", "error", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the re-anchor could not be written")
	}
}

func actorID(r *http.Request) objectids.UserID {
	if principal, ok := auth.UserFromContext(r.Context()); ok {
		if id, resolved := principal.OwningUserID(); resolved {
			return id
		}
	}
	return objectids.UserID{}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
