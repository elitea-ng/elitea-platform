package browserauth

// Sign-in failure and limiter signals (ADR-0058 decision 3, story E2.1,
// issue #2357).
//
// Each failure branch of the Form, OIDC and SAML sign-in, the source-range
// refusal of the sealed break-glass sign-in (issue 3341), and each refusal
// by the sign-in attempt limiter, hands one refusal to the request's signal sink
// (internal/accesssignal), which offers it to the security signal buffer's
// pre-authentication budget. The reason is one value of the closed set
// below (a label of the signal, never text the caller supplied); the test
// signal_reasons_test.go fails when a reason outside it is declared.
//
// A refusal is never failed, slowed or changed by its signal: the sink only
// enqueues (Offer never blocks), and the signal is built after the answer is
// decided. A 500 or 503 (an identity provider or a database that did not
// answer) is a dependency fault and gives no signal.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// SignInFailureReason is why a sign-in failed: one value of the closed set.
type SignInFailureReason string

// The closed reason set of access.authn_failed on the sign-in planes.
const (
	// SignInBadCredentials: the Form login and password matched no
	// configured user (a wrong password, an unknown login, a malformed
	// submission: one answer for all).
	SignInBadCredentials SignInFailureReason = "bad_credentials"
	// SignInStaleTransaction: the sign-in transaction or its session was
	// expired, already consumed or replaced, or the session cookie went
	// away before the form was posted.
	SignInStaleTransaction SignInFailureReason = "stale_transaction"
	// SignInFormUserMisconfigured: the password was right; the Form user
	// has no usable email address configured.
	SignInFormUserMisconfigured SignInFailureReason = "form_user_misconfigured"
	// SignInRequestInvalid: the completion request was malformed.
	SignInRequestInvalid SignInFailureReason = "request_invalid"
	// SignInStateInvalid: the OIDC state, nonce binding or PKCE cookie is
	// missing or does not belong to this callback, or the SAML login
	// request cookie is.
	SignInStateInvalid SignInFailureReason = "state_invalid"
	// SignInCodeMissing: an OIDC callback without an authorization code
	// and without a provider error.
	SignInCodeMissing SignInFailureReason = "code_missing"
	// SignInCodeRejected: the identity provider refused to exchange the
	// authorization code (it answered 4xx).
	SignInCodeRejected SignInFailureReason = "code_rejected"
	// SignInProviderRefused: the identity provider ended the sign-in with
	// an error instead of a code (cancelled or refused at the provider).
	SignInProviderRefused SignInFailureReason = "provider_refused"
	// SignInTokenInvalid: the id_token failed verification (signature,
	// issuer, audience, authorized party, nonce, Entra rules).
	SignInTokenInvalid SignInFailureReason = "token_invalid"
	// SignInAssertionInvalid: the SAML response is missing, or its
	// assertion failed verification or is not acceptable.
	SignInAssertionInvalid SignInFailureReason = "assertion_invalid"
	// SignInAuthenticationNotRecent: a sign-in that must prove a recent
	// authentication carried none (auth_time, AuthnInstant).
	SignInAuthenticationNotRecent SignInFailureReason = "authentication_not_recent"
	// SignInEmailMissing: the identity carries no usable email address.
	SignInEmailMissing SignInFailureReason = "email_missing"
	// SignInEmailUnverified: the identity provider states the address is
	// not verified, or a new subject must have a verified one.
	SignInEmailUnverified SignInFailureReason = "email_unverified"
	// SignInAccountSuspended: the account exists and is suspended.
	SignInAccountSuspended SignInFailureReason = "account_suspended"
	// SignInReservedAccount: single sign-on named the reserved break-glass
	// account.
	SignInReservedAccount SignInFailureReason = "reserved_account"
	// SignInIdentityConflict: the subject and the address name two
	// accounts, or the account may not be adopted by this provider.
	SignInIdentityConflict SignInFailureReason = "identity_conflict"
	// SignInProvisioningFailed: provisioning refused the identity for
	// another stated reason.
	SignInProvisioningFailed SignInFailureReason = "provisioning_failed"
	// SignInSourceNotAllowed: the sealed break-glass sign-in refused a
	// client outside its configured source ranges, or whose address could
	// not be resolved through the trusted proxy list (issue 3341).
	SignInSourceNotAllowed SignInFailureReason = "source_not_allowed"
)

// SignInFailureReasons is the closed set, in declaration order.
func SignInFailureReasons() []SignInFailureReason {
	return []SignInFailureReason{
		SignInBadCredentials, SignInStaleTransaction, SignInFormUserMisconfigured, SignInRequestInvalid,
		SignInStateInvalid, SignInCodeMissing, SignInCodeRejected, SignInProviderRefused,
		SignInTokenInvalid, SignInAssertionInvalid, SignInAuthenticationNotRecent,
		SignInEmailMissing, SignInEmailUnverified, SignInAccountSuspended, SignInReservedAccount,
		SignInIdentityConflict, SignInProvisioningFailed, SignInSourceNotAllowed,
	}
}

// Valid reports whether r is in the closed set.
func (r SignInFailureReason) Valid() bool {
	for _, known := range SignInFailureReasons() {
		if r == known {
			return true
		}
	}
	return false
}

// SignInPlane is the sign-in plane a refusal was decided on.
type SignInPlane string

// The sign-in planes.
const (
	SignInPlaneForm SignInPlane = "form"
	SignInPlaneOIDC SignInPlane = "oidc"
	SignInPlaneSAML SignInPlane = "saml"
	// SignInPlaneSealed is the sealed break-glass sign-in page (ADR-0059
	// decision 5; issue 3341).
	SignInPlaneSealed SignInPlane = "sealed"
)

// SignInFailure is what a failed sign-in knows about itself, decided by the
// code that refused it. It never holds text the caller supplied.
type SignInFailure struct {
	Reason SignInFailureReason
	// UserID is the account that authenticated and was then refused (a
	// suspended account after a valid password or a valid assertion): the
	// signal's actor. 0 when none.
	UserID objectids.UserID
	// AccountIdentifier is the CONFIGURED email of the account the attempt
	// named without authenticating (a Form user whose login matched and
	// whose password did not). The signal names that person as its target,
	// never as its actor; the consumer resolves the address to the person
	// off the request path and never stores it. Empty when no account
	// matched.
	AccountIdentifier string
}

// RecordSignInFailure hands one failed sign-in to the signal sink the
// request carries (none: nothing). A reason outside the closed set is not
// sent. It never blocks.
func RecordSignInFailure(request *http.Request, plane SignInPlane, failure SignInFailure) {
	if request == nil || !failure.Reason.Valid() || accesssignal.SinkFrom(request.Context()) == nil {
		return
	}
	refusal := accesssignal.Refusal{
		Kind:   accesssignal.KindAuthnFailed,
		Reason: string(failure.Reason),
		Plane:  string(plane),
	}
	if failure.UserID.Valid() {
		refusal.UserGUID = failure.UserID
	} else {
		refusal.AccountIdentifier = failure.AccountIdentifier
	}
	accesssignal.Emit(request.Context(), accesssignal.Request(request, refusal))
}

// RecordSignInThrottled hands one limiter refusal to the request's signal
// sink, with the limiter's own client key (the key the attempt was counted
// under, which may be the proxy peer when the client could not be
// resolved). It never blocks.
func RecordSignInThrottled(request *http.Request, plane SignInPlane, stage BrowserAttemptStage, clientKey string) {
	if request == nil || stage == "" || accesssignal.SinkFrom(request.Context()) == nil {
		return
	}
	accesssignal.Emit(request.Context(), accesssignal.Request(request, accesssignal.Refusal{
		Kind:      accesssignal.KindAuthnThrottled,
		Stage:     string(stage),
		Plane:     string(plane),
		ClientKey: clientKey,
	}))
}

// PlaneOf is the sign-in plane of a limiter stage ("" for a stage of no
// sign-in plane).
func PlaneOf(stage BrowserAttemptStage) SignInPlane {
	switch stage {
	case BrowserAttemptFormBegin, BrowserAttemptFormCredential:
		return SignInPlaneForm
	case BrowserAttemptOIDCBegin, BrowserAttemptOIDCCallback:
		return SignInPlaneOIDC
	case BrowserAttemptSAMLBegin, BrowserAttemptSAMLACS:
		return SignInPlaneSAML
	case BrowserAttemptSealedCredential:
		return SignInPlaneSealed
	}
	return ""
}
