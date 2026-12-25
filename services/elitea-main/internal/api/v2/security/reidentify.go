package security

// Re-identification of a pseudonym with a stated reason (ADR-0058 section 7
// and decision 8, story E7.3, issue 2431):
//
//	POST /api/v2/admin/security_signals/administration/reidentify
//	     {signal_id, role, reason_code, hold_id?}
//	     central security.signals.reidentify (administration mode)
//
// On a pseudonymous sink, and in the console, a person is a pseudonym or a
// subject surrogate. A holder of security.signals.reidentify, which no
// built-in role holds, names the signal by its event id (the same on every
// sink) and the place of the person in it, and states why:
//
//	actor     the signal's actor (subject or affected)
//	affected  the person the signal is about (its person target)
//	author    the author of the content (signal.provenance.author)
//
// The reason is a code from a fixed list (v2.yaml AccessReasonCode), never
// free text: it goes into a chained audit event, which cannot be erased.
// legal_hold also names the hold (hold_id), which must be an active `user`
// hold on the person.
//
// The answer is the person (user id, display name and e-mail), or that the
// person is erased (the mapping row is gone: no name, no id). An
// erasure-pending person (deleted, kept for a hold) resolves only for
// legal_hold naming an active hold on that person (securitysignal.Resolve,
// ConsoleForHold); any other reason is refused with 403, one body for every
// refused reason.
//
// Every answer that resolves, finds the person erased or refuses the reason
// writes one ai.elitea.security.v1.subject.reidentified event before it is
// sent, and an attempt the trail cannot record is refused (503). The event
// holds the resolver, the signal, the role and the reason codes, never the
// person. The person goes only into this answer, which is never cached
// (Cache-Control: no-store); nothing here logs it, signals it or keeps it.
//
// Under a break-glass elevation this action is `deny` (decision 8 rule 7):
// the action table holds the value, and ADR-0059 binds it through the
// action name ActionReidentifyResolve.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// AdminReidentifyPath is the route, relative to /api/v2/admin.
const AdminReidentifyPath = "/security_signals/administration/reidentify"

// PermissionReidentify gates the route (shared 0327 declares it; no
// migration grants it to a built-in role).
const PermissionReidentify = adminaccess.SecuritySignalsReidentify

// ActionReidentifyResolve is the stable name of the action: the audit
// action of the request's row and of its security audit event. ADR-0059
// binds its elevation rule to this name.
const ActionReidentifyResolve = "security.signals.reidentify.resolve"

// The roles a request names: where the person stands in the signal.
const (
	RoleActor    = "actor"
	RoleAffected = "affected"
	RoleAuthor   = "author"
)

// ReidentifyRoles are every role, in the contract's order.
var ReidentifyRoles = []string{RoleActor, RoleAffected, RoleAuthor}

// ReasonLegalHold is the reason code that names a legal hold.
const ReasonLegalHold = "legal_hold"

// ReidentifyReasonCodes are the reason codes of a re-identification (v2.yaml
// AccessReasonCode): the access reasons of an evidence read, and legal_hold.
var ReidentifyReasonCodes = []string{
	"incident_investigation", "user_report", "legal_request", "routine_review", "other", ReasonLegalHold,
}

// The outcomes of a re-identification.
const (
	// OutcomeResolved: the answer names the person.
	OutcomeResolved = "resolved"
	// OutcomeErased: the person was erased; the answer names nobody.
	OutcomeErased = "erased"
	// OutcomeRefused: the stated reason does not serve this person (an
	// erasure-pending person with a reason that names no active hold on
	// them, or a hold that does not name them). Answered 403.
	OutcomeRefused = "refused"
	// OutcomeNotFound: the signal is unknown or names no person in the
	// role. Audited only (as a deny); answered 404 like every other miss,
	// so probing for which signals name a person leaves a trail.
	OutcomeNotFound = "not_found"
)

// reidentifyRefused is the one body of every refused reason.
const reidentifyRefused = "the stated reason does not allow this person to be resolved"

// noPersonInRole is the one body of an unknown signal and of a signal that
// names no person in the role.
const noPersonInRole = "no security signal names a person in this role"

// maxReidentifyBody bounds the request body.
const maxReidentifyBody = 1024

// SignalSubjects are a ledger row's person surrogates (the hold key
// columns of shared 0308): each is an issued surrogate, or "".
type SignalSubjects struct {
	// ID is the ledger row id; ProjectID its partition (0 the platform).
	ID        int64
	EventID   string
	ProjectID objectids.ProjectID
	Actor     string
	Target    string
	Author    string
}

// surrogate is the surrogate of role, or "" when the signal names no person
// there.
func (s SignalSubjects) surrogate(role string) string {
	switch role {
	case RoleActor:
		return s.Actor
	case RoleAffected:
		return s.Target
	case RoleAuthor:
		return s.Author
	default:
		return ""
	}
}

// Person is a resolved person. DisplayName and Email are nil when the
// account no longer exists (an erasure-pending person: the account was
// deleted and the mapping kept for a hold).
type Person struct {
	UserID      objectids.UserID `json:"user_id"`
	DisplayName *string          `json:"display_name"`
	Email       *string          `json:"email"`
}

// Resolution is what the store found for a surrogate.
type Resolution struct {
	// Outcome is OutcomeResolved, OutcomeErased or OutcomeRefused.
	Outcome string
	// Person is set for OutcomeResolved only.
	Person *Person
}

// Reidentification is the audit record of one attempt: never the person.
type Reidentification struct {
	ResolverID objectids.UserID
	Signal     SignalSubjects
	Role       string
	ReasonCode string
	// HoldID is the hold the reason names; the zero id for any other reason.
	HoldID  objectids.ObjectID
	Outcome string
}

// ReidentifyStore is what the route needs. *ReidentifyPostgresStore
// implements it.
type ReidentifyStore interface {
	// SignalSubjects reads a signal of any partition by its event id;
	// ErrNotFound when there is none.
	SignalSubjects(ctx context.Context, eventID string) (SignalSubjects, error)
	// ResolveSubject resolves surrogate for the stated reason: holdID is
	// the hold of a legal_hold reason, the zero id for any other.
	ResolveSubject(ctx context.Context, surrogate string, holdID objectids.ObjectID) (Resolution, error)
	// RecordReidentification writes the security audit event of one
	// attempt, in its own transaction. An error means nothing was written.
	RecordReidentification(ctx context.Context, rec Reidentification) error
}

// ReidentifyHandler serves the route.
type ReidentifyHandler struct{ store ReidentifyStore }

// NewReidentifyHandler builds the handler. A nil store (no database)
// answers 503.
func NewReidentifyHandler(store ReidentifyStore) *ReidentifyHandler {
	if p, ok := store.(*ReidentifyPostgresStore); ok && p == nil {
		store = nil
	}
	return &ReidentifyHandler{store: store}
}

// ReidentifyRequest is the body.
type ReidentifyRequest struct {
	SignalID   string              `json:"signal_id"`
	Role       string              `json:"role"`
	ReasonCode string              `json:"reason_code"`
	HoldID     *objectids.ObjectID `json:"hold_id,omitempty"`
}

// ReidentifyAnswer is the wire shape (v2.yaml SecuritySignalReidentification).
type ReidentifyAnswer struct {
	SignalID string `json:"signal_id"`
	Role     string `json:"role"`
	// Outcome is resolved or erased.
	Outcome string  `json:"outcome"`
	Person  *Person `json:"person"`
}

// Reidentify resolves the person of one role of one signal.
func (h *ReidentifyHandler) Reidentify(w http.ResponseWriter, r *http.Request) {
	// Every answer of this route, refusals included, is never cached.
	w.Header().Set("Cache-Control", "no-store")
	if h == nil || h.store == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	// The resolver is the audit principal of the attempt. The route sits
	// behind the authentication middleware, which signals every refusal; this
	// guard refuses a principal that names no owning user (a service token).
	principal, _ := auth.UserFromContext(r.Context())
	resolver, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "re-identification needs a signed-in user")
		return
	}
	body, ok := readReidentifyRequest(w, r)
	if !ok {
		return
	}
	var holdID objectids.ObjectID
	if body.HoldID != nil {
		holdID = *body.HoldID
	}
	signal, surrogate, found, ok := h.subject(w, r, body)
	if !ok {
		return
	}
	if !found {
		// A miss is an attempt too: it is audited before the one 404.
		if !h.record(w, r, Reidentification{
			ResolverID: resolver, Signal: signal, Role: body.Role, ReasonCode: body.ReasonCode, HoldID: holdID, Outcome: OutcomeNotFound,
		}) {
			return
		}
		annotateReidentify(r.Context(), signal, body)
		apierr.WriteStatus(w, http.StatusNotFound, noPersonInRole)
		return
	}
	resolved, err := h.store.ResolveSubject(r.Context(), surrogate, holdID)
	if err != nil {
		// The store could not be read: nobody is resolved, and the audit
		// store is the same database, so nothing is recorded either.
		slog.ErrorContext(r.Context(), "security signal re-identification: resolve failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the person")
		return
	}
	if !h.record(w, r, Reidentification{
		ResolverID: resolver, Signal: signal, Role: body.Role, ReasonCode: body.ReasonCode, HoldID: holdID, Outcome: resolved.Outcome,
	}) {
		return
	}
	annotateReidentify(r.Context(), signal, body)
	switch resolved.Outcome {
	case OutcomeResolved:
		writeJSON(w, http.StatusOK, ReidentifyAnswer{SignalID: signal.EventID, Role: body.Role, Outcome: OutcomeResolved, Person: resolved.Person})
	case OutcomeErased:
		writeJSON(w, http.StatusOK, ReidentifyAnswer{SignalID: signal.EventID, Role: body.Role, Outcome: OutcomeErased})
	default:
		apierr.WriteStatus(w, http.StatusForbidden, reidentifyRefused)
	}
}

// record audits one attempt. When it cannot, it answers 503 and the
// attempt is refused.
func (h *ReidentifyHandler) record(w http.ResponseWriter, r *http.Request, rec Reidentification) bool {
	if err := h.store.RecordReidentification(r.Context(), rec); err != nil {
		slog.ErrorContext(r.Context(), "security signal re-identification not audited, refusing it", "err", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the re-identification could not be recorded in the audit trail")
		return false
	}
	return true
}

// readReidentifyRequest decodes and checks the body: a known role, a reason
// code from the list, and a hold exactly when the reason is legal_hold.
func readReidentifyRequest(w http.ResponseWriter, r *http.Request) (ReidentifyRequest, bool) {
	var body ReidentifyRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxReidentifyBody)
	if !decodeReviewBody(w, r, &body, true) {
		return ReidentifyRequest{}, false
	}
	switch {
	case !slices.Contains(ReidentifyReasonCodes, body.ReasonCode):
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code is required: one of the access reason codes")
	case !slices.Contains(ReidentifyRoles, body.Role):
		apierr.WriteStatus(w, http.StatusBadRequest, "role must be actor, affected or author")
	case body.ReasonCode == ReasonLegalHold && (body.HoldID == nil || !body.HoldID.Valid()):
		apierr.WriteStatus(w, http.StatusBadRequest, "reason_code legal_hold needs the hold_id of the hold")
	case body.ReasonCode != ReasonLegalHold && body.HoldID != nil:
		apierr.WriteStatus(w, http.StatusBadRequest, "hold_id is taken only with reason_code legal_hold")
	default:
		return body, true
	}
	return ReidentifyRequest{}, false
}

// subject reads the signal and the surrogate of the role. found is false
// for an unknown or malformed signal id and for a signal with no person in
// the role (the signal is then the one read, or zero). ok is false only
// when the store could not be read, which it has answered.
func (h *ReidentifyHandler) subject(w http.ResponseWriter, r *http.Request, body ReidentifyRequest) (signal SignalSubjects, surrogate string, found, ok bool) {
	id, err := uuid.Parse(body.SignalID)
	if err != nil {
		return SignalSubjects{}, "", false, true
	}
	signal, err = h.store.SignalSubjects(r.Context(), id.String())
	if errors.Is(err, ErrNotFound) {
		return SignalSubjects{}, "", false, true
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal re-identification: read the signal", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal")
		return SignalSubjects{}, "", false, false
	}
	surrogate = signal.surrogate(body.Role)
	if surrogate == "" {
		return signal, "", false, true
	}
	return signal, surrogate, true, true
}

// annotateReidentify names the action, the signal, the role and the reason
// code in the request's admin audit row. Never the person.
func annotateReidentify(ctx context.Context, signal SignalSubjects, body ReidentifyRequest) {
	annotation := audit.Annotation{
		Action:     ActionReidentifyResolve,
		EntityType: "security_signal",
		EntityName: strings.TrimSpace("reason:" + body.ReasonCode + " role:" + body.Role + " " + signal.EventID),
	}
	if event, err := objectids.ParseObjectID(signal.EventID); err == nil {
		annotation.EntityGUID = &event
	}
	if signal.ProjectID.Valid() {
		project := signal.ProjectID
		annotation.ProjectID = &project
	}
	audit.Annotate(ctx, annotation)
}
