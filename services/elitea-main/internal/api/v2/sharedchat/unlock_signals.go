package sharedchat

// Shared-link unlock refusals become security signals (ADR-0058 decision 3,
// story E2.3, issue #2359).
//
// A failed unlock is one access.authn_failed, and a refusal of the attempt
// budget one access.authn_throttled, handed to the request's sink
// (internal/accesssignal), which only enqueues: the 403 and the 429, their
// bodies, their headers and their timing are unchanged, and the decoy
// verification still runs for every well-formed token. The attempt budget is
// per replica (attemptBudget is in memory): the throttled signal comes from
// the replica that refused.
//
// A signal holds the reason, the plane and the route template, never the
// link token, its hash, the link's id or the typed password. The refusal for
// a link the server resolved belongs to that link's project; one for an
// unknown or malformed token, and a budget refusal (decided before the link
// is read, and the refusing code adds no read), belong to the platform
// partition. The reason tells an unknown link from a wrong password only in
// the signal, never in the answer.
//
// A request that presents no password raises nothing (owner decision on
// #3259: a request with no credential is not an authentication failure).
// The slot refusal (every verification slot busy) is a capacity answer, not
// a refusal of the client, and raises nothing.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// SignalPlane is the plane label of a shared-link unlock refusal.
const SignalPlane = "shared_link"

// SignalStage is the limiter stage of the attempt budget.
const SignalStage = "shared_link_unlock"

// The reasons of a failed unlock: a closed set.
const (
	// SignalReasonTokenMalformed: the path token has the wrong shape.
	SignalReasonTokenMalformed = "token_malformed"
	// SignalReasonLinkUnknown: no live link has this token.
	SignalReasonLinkUnknown = "link_unknown"
	// SignalReasonPasswordInvalid: the link resolved; the password is wrong
	// (or the link has none).
	SignalReasonPasswordInvalid = "password_invalid"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{SignalReasonTokenMalformed, SignalReasonLinkUnknown, SignalReasonPasswordInvalid}

// signalUnlockFailed hands one failed unlock to the request's signal sink.
// projectID is the resolved link's project id, or "" for the platform.
func signalUnlockFailed(r *http.Request, projectID, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, ProjectID: objectids.ProjectIDFromInt64(signalProject(projectID)), Reason: reason, Plane: SignalPlane,
	}))
}

// signalUnlockThrottled hands one attempt budget refusal to the request's
// signal sink.
func signalUnlockThrottled(r *http.Request) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnThrottled, Stage: SignalStage, Plane: SignalPlane,
	}))
}

// signalProject is the partition of a resolved link: its project id when it
// is one, else the platform.
func signalProject(projectID string) int64 {
	id, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}
