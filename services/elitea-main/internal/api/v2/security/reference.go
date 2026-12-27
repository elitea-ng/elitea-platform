package security

// The notice reference lookup (ADR-0058 decisions 4 and 10, story E5.2b,
// issue 2668):
//
//	GET /api/v2/console/security_signals/references/{reference}
//	    any partition; central security.signals.view
//	GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/references/{reference}
//	    the path project only; security.signals.project.view
//
// A person who was refused quotes the reference of the blocked notice; an
// administrator resolves it here to the signal, or, for a refusal that was
// folded into a coalescing window, to the window's summary signal (or the
// window itself while it is still open). The reference is 128 random bits
// written as 32 hex characters (securitysignal.NewReference). The path
// parameter is checked to be exactly that before anything is read: an event
// id, whose form is a uuid with dashes, is refused with 400, so no route
// takes an event id where a reference is expected.
//
// A reference of another project, an unknown one and an expired one (its
// signal or window was pruned by retention, which deletes the reference
// with it, or its window closed with no summary) answer the same 404 after
// the same single lookup: the lookup filters by the caller's partition in
// SQL, so the three cases do the same work and say the same thing.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The reference route patterns, relative to their groups.
const (
	AdminReferencePath   = "/security_signals/references/{reference}"
	ProjectReferencePath = "/security_signals/prompt_lib/{projectID}/references/{reference}"
)

// ReferenceParam is the path parameter of both reference routes.
const ReferenceParam = "reference"

// referenceNotFound is the one body of every reference miss.
const referenceNotFound = "no security signal holds this reference"

// The resolution kinds.
const (
	// ResolvedSignal is the signal the reference was written for.
	ResolvedSignal = "signal"
	// ResolvedWindowSummary is the summary signal of the window that folded
	// the refusal.
	ResolvedWindowSummary = "window_summary"
	// ResolvedOpenWindow is a window that folded the refusal and has no
	// summary yet (the sweeper writes it once the window ends).
	ResolvedOpenWindow = "open_window"
)

// referenceForm is a notice reference in the path: 32 hex characters. Upper
// case is forgiven (a person copies it into a ticket); the stored form is
// lower case (securitysignal.ValidReference).
var referenceForm = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// validReference reports whether s is a notice reference. A uuid with
// dashes (an event id) is not one.
func validReference(s string) bool { return referenceForm.MatchString(s) }

// ResolvedReference is what the store found for a reference in the
// caller's partition.
type ResolvedReference struct {
	// Signal is the ledger row the reference resolves to: the signal it was
	// written for, or the window's summary. Nil for an open window.
	Signal *Record
	// Window is set when the reference was written for a folded refusal.
	Window *WindowSummary
}

// ReferenceResolver resolves notice references. *PostgresStore implements it.
type ReferenceResolver interface {
	// ResolveReference looks reference (32 lower-case hex characters) up;
	// projectID, when set, is the only partition it may resolve in.
	// ErrNotFound for an unknown, expired or other-partition reference.
	ResolveReference(ctx context.Context, reference string, projectID *objectids.ProjectID) (ResolvedReference, error)
}

// WindowSummary is a coalescing window as the reference lookup shows it:
// counts and times, no subject.
type WindowSummary struct {
	ProjectID   objectids.ProjectID `json:"project_id"`
	Type        string              `json:"type"`
	WindowStart time.Time           `json:"window_start"`
	WindowEnd   time.Time           `json:"window_end"`
	FirstSeen   time.Time           `json:"first_seen"`
	LastSeen    time.Time           `json:"last_seen"`
	Count       int64               `json:"count"`
	ClosedAt    *time.Time          `json:"closed_at"`
}

// ReferenceResolution is the wire shape (v2.yaml
// SecuritySignalReferenceResolution).
type ReferenceResolution struct {
	// ResolvedTo is signal, window_summary or open_window.
	ResolvedTo string `json:"resolved_to"`
	// Signal is the signal or the window's summary; null for an open
	// window.
	Signal *SignalDetail `json:"signal"`
	// Window is the window that folded the refusal; null when the
	// reference was written for a ledger row of its own.
	Window *WindowSummary `json:"window"`
}

// AdminReference resolves a reference in any partition.
func (h *Handler) AdminReference(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	reference, ok := pathReference(w, r)
	if !ok {
		return
	}
	h.reference(w, r, reference, nil)
}

// ProjectReference resolves a reference in the path project only.
func (h *Handler) ProjectReference(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	reference, ok := pathReference(w, r)
	if !ok {
		return
	}
	h.reference(w, r, reference, &projectID)
}

// pathReference is the ONLY reader of the reference parameter
// (handler_test.go walks the package to keep it so): anything but 32 hex
// characters, an event id among them, is refused before a lookup.
func pathReference(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := chi.URLParam(r, ReferenceParam)
	if !validReference(raw) {
		apierr.WriteStatus(w, http.StatusBadRequest,
			"reference must be the 32-character reference of a blocked notice, not a signal id")
		return "", false
	}
	return strings.ToLower(raw), true
}

func (h *Handler) reference(w http.ResponseWriter, r *http.Request, reference string, projectID *objectids.ProjectID) {
	resolver, ok := h.store.(ReferenceResolver)
	if !ok {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	found, err := resolver.ResolveReference(r.Context(), reference, projectID)
	if errors.Is(err, ErrNotFound) {
		apierr.WriteStatus(w, http.StatusNotFound, referenceNotFound)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal reference lookup failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the reference")
		return
	}
	out := ReferenceResolution{Window: found.Window}
	switch {
	case found.Signal != nil:
		view, err := decode(*found.Signal)
		if err != nil {
			slog.ErrorContext(r.Context(), "security signal row does not decode", "ledger_id", found.Signal.ID, "err", err)
			apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the reference")
			return
		}
		detail := view.detail()
		out.Signal = &detail
		out.ResolvedTo = ResolvedSignal
		if found.Window != nil {
			out.ResolvedTo = ResolvedWindowSummary
		}
	case found.Window != nil:
		out.ResolvedTo = ResolvedOpenWindow
	default:
		apierr.WriteStatus(w, http.StatusNotFound, referenceNotFound)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
