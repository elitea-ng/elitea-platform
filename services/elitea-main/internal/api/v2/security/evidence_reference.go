package security

// The evidence reference of a signal's detail (ADR-0058 decision 7, story
// E5.4b, issue 2669).
//
// A signal whose locator names a step side of its run gets, in
// signal.evidence.ref of its detail, the same signed, expiring reference
// the export's reference level mints (securitysignal.MintStepReference),
// so the console's evidence link can follow it through the resolve route
// of its surface. Only a caller who may follow it gets it: the central
// detail mints for a holder of runs.evidence.read in the administration
// mode (the central resolve route's gate), the project detail for a holder
// of runs.evidence.read in the path project (the project resolve route's
// gate). Any other caller gets no ref, and the field says nothing about who
// can read evidence. A stored ref is never passed through: the ledger keeps
// none, and a detail carries only what this file minted.
//
// The reference is a capability: never logged, never put in a URL. It is
// minted for stored content and, for the console, for content that expired
// (the resolve route answers the expiry, which the drawer shows). A signal
// with no step (a direct /llm call, a desktop local turn), a step with no
// stored content, a missing signing key or a failed status read gives no
// ref; the detail is still answered.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// PermissionEvidenceRead is the permission a detail's reference needs, on
// the surface of the detail (shared 0205, 0327).
const PermissionEvidenceRead = adminaccess.RunsEvidenceRead

// HoldsInProject answers whether the request's caller holds a permission
// in the named project, the default-mode check of a project route. It is
// a distinct type from HoldsCentral so the two checks cannot be swapped at
// the composition root.
type HoldsInProject func(r *http.Request, projectID string) (bool, error)

// EvidenceReferences composes the detail's reference.
type EvidenceReferences struct {
	// Signer mints the references; nil is a missing key (no ref).
	Signer securitysignal.ReferenceSigner
	// Steps reads the content status of the step side.
	Steps securitysignal.StepStatusSource
	// CentralRead answers whether the caller holds runs.evidence.read in
	// the administration mode (the projectID argument is unused).
	CentralRead HoldsCentral
	// ProjectRead answers whether the caller holds runs.evidence.read in
	// the project.
	ProjectRead HoldsInProject
	// Now is the clock of the expiry; nil is time.Now.
	Now func() time.Time
}

// WithEvidenceReferences enables the detail's reference. Without it no
// detail carries one.
func (h *Handler) WithEvidenceReferences(refs EvidenceReferences) *Handler {
	h.refs = &refs
	return h
}

// evidenceReference sets or clears out.Signal.Evidence.Ref for the caller.
// projectID is the path project of the project surface, nil centrally.
// Its cost on a detail read is bounded: nothing for a signal that names no
// run step; else one permission check, and only for a holder one status
// read of one step by its key and one signature. The console reads the
// detail on opening the drawer and after a triage change (its queries stay
// fresh for 30 s), so the reference is not minted per keystroke or poll.
func (h *Handler) evidenceReference(r *http.Request, out *SignalDetail, rowID int64, projectID *objectids.ProjectID) {
	clearReference(&out.Signal)
	if h.refs == nil || h.refs.Steps == nil {
		return
	}
	run := ""
	if out.Correlation.ExecutionID != nil {
		run = *out.Correlation.ExecutionID
	}
	stepRef := ""
	if out.Signal.Locator != nil {
		stepRef = out.Signal.Locator.StepRef
	}
	if out.ProjectID == nil {
		return // a platform signal names no step
	}
	key, ok := securitysignal.StepReferenceKey(*out.ProjectID, run, stepRef)
	if !ok || !h.mayFollow(r, projectID) {
		return
	}
	statuses, err := h.refs.Steps.StepContentStatuses(r.Context(), []securitysignal.StepKey{key})
	if err != nil {
		slog.WarnContext(r.Context(), "security signal detail: the step content status could not be read; no evidence reference", "error", err)
		return
	}
	now := time.Now
	if h.refs.Now != nil {
		now = h.refs.Now
	}
	codec := securitysignal.ReferenceCodec{Signer: h.refs.Signer}
	token, _ := securitysignal.MintStepReference(codec, securitysignal.ReferenceForConsole, rowID, key, statuses[key], now())
	if token == "" {
		return
	}
	evidence := securitysignal.SignalEvidence{Ref: token}
	if out.Signal.Evidence != nil {
		evidence.Digest = out.Signal.Evidence.Digest
	}
	out.Signal.Evidence = &evidence
}

// mayFollow answers whether the caller holds runs.evidence.read on the
// surface of the detail. A failed check is no: the detail goes without.
func (h *Handler) mayFollow(r *http.Request, projectID *objectids.ProjectID) bool {
	var check func(*http.Request, string) (bool, error)
	project := ""
	switch {
	case projectID == nil && h.refs.CentralRead != nil:
		check = h.refs.CentralRead
	case projectID != nil && h.refs.ProjectRead != nil:
		check, project = h.refs.ProjectRead, (*projectID).String()
	}
	if check == nil {
		return false
	}
	held, err := check(r, project)
	if err != nil {
		slog.WarnContext(r.Context(), "security signal detail: the evidence read permission could not be checked; no evidence reference", "error", err)
		return false
	}
	return held
}

// clearReference removes any ref from the signal, keeping its digest.
func clearReference(s *securitysignal.Signal) {
	if s.Evidence == nil || s.Evidence.Ref == "" {
		return
	}
	if s.Evidence.Digest == "" {
		s.Evidence = nil
		return
	}
	s.Evidence = &securitysignal.SignalEvidence{Digest: s.Evidence.Digest}
}
