package middleware

// Authentication refusals become signals (ADR-0058 decision 3, story E2.2,
// issue #2358).
//
// The two refusal log writers, logCredentialRefusal and logPrincipalRefusal,
// are the one emit point: each refusal they log hands one access.authn_failed
// to the request's signal sink (internal/accesssignal), so a new branch
// cannot log a refusal without signalling it. The signal is handed over
// after the decision and never waits: the sink only enqueues (the buffer's
// Offer never blocks), so no status, body, header or timing moves.
//
// Which reasons signal is a closed table (authnSignalled): every reason the
// two writers can log has a row, and authn_signals_test.go fails when a new
// reason has none. A dependency fault (a store that did not answer, 503) is
// not a statement about the caller and gives no signal; nor does the
// step-up refusal of an authenticated session (reauthentication_required),
// whose credential was accepted; nor does a request that carried no
// credential at all (no_credential, owner decision on #3259): routine
// signed-out traffic is not an authentication failure.
//
// Budgets: a refused credential has no trusted principal, so its signal is
// pre-authentication, also for principal_inactive (the account is known,
// the request is not authenticated). The one exception is run_token_scope:
// the run token and its principal were validated and the request named
// another project or execution, so it is an authenticated caller's signal.
//
// The signal holds the reason, the credential source and the route
// template, nothing the caller sent: no cookie name or value, no token.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// authnSignalled is, for every reason the refusal writers log, whether it
// gives an access.authn_failed signal.
var authnSignalled = map[string]bool{
	// No credential at all: routine signed-out traffic, not an
	// authentication failure (owner decision on #3259).
	reasonNoCredential: false,
	// Credential refusals (401, or 403 for a run token).
	reasonSessionSecretAbsent:            true,
	reasonSessionMalformed:               true,
	reasonSessionBadSignature:            true,
	reasonSessionExpired:                 true,
	reasonSessionSubject:                 true,
	reasonServerSessionUnknown:           true,
	reasonServerSessionRevoked:           true,
	reasonServerSessionExpired:           true,
	reasonServerSessionIdle:              true,
	reasonLegacySessionRejected:          true,
	reasonAuthorizationHeaderMalformed:   true,
	reasonAuthorizationSchemeUnsupported: true,
	reasonTokenRejected:                  true,
	reasonTokenValidatorAbsent:           true,
	reasonDeviceRevoked:                  true,
	reasonLegacyPATFormat:                true,
	reasonMCPTokenNotAccepted:            true,
	reasonFormSessionRejected:            true,
	reasonSealedSessionUnsupported:       true,
	reasonRunTokenAudience:               true,
	reasonRunTokenScope:                  true,
	reasonInternalOBOAudience:            true,
	reasonInternalOBOScope:               true,
	reasonInternalOBORejected:            true,
	reasonResourceScopeMissing:           true,
	// Principal refusals: the credential was valid, the principal is not.
	reasonPrincipalInactive: true,
	reasonValidatorAbsent:   true,
	// A valid sign-in at a resource an administrator switched off: the
	// credential was accepted, the setting refuses it, and every retry of every
	// client would signal; the switch itself is on the audit trail.
	reasonResourceDisabled: false,
	// Dependency faults (503): nothing about the caller was read.
	reasonServerSessionUnreadable: false,
	reasonTokenStoreUnavailable:   false,
	reasonPrincipalUnavailable:    false,
	// A step-up of an authenticated session: the credential was accepted.
	CodeReauthenticationRequired: false,
}

// authnRefusal is what one refusal tells its signal beyond the reason.
type authnRefusal struct {
	// userID is the account the refused request named through a valid
	// credential (a principal refusal, a run token outside its scope); 0
	// when the credential itself was refused.
	userID objectids.UserID
	// authenticated: the credential and the principal were validated.
	authenticated bool
}

// signalAuthnRefusal hands one refusal to the request's sink when its
// reason's row says it signals. A reason without a row signals nothing (it
// may be a dependency fault); the table test keeps every reason in a row.
func signalAuthnRefusal(r *http.Request, source, reason string, refusal authnRefusal) {
	if r == nil || !authnSignalled[reason] || accesssignal.SinkFrom(r.Context()) == nil {
		return
	}
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind:          accesssignal.KindAuthnFailed,
		Reason:        reason,
		Plane:         source,
		UserGUID:      refusal.userID,
		Authenticated: refusal.authenticated,
	}))
}
