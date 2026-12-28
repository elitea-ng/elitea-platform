package auth

// The single-sign-on planes' failure signals (ADR-0058 E2.1, issue #2357).
//
// Each refusal of the OIDC callback and of the SAML assertion consumer
// service hands one access.authn_failed to the request's signal sink
// (browserapp.RecordSignInFailure), after its answer is written: the status,
// body, headers and timing of the answer do not depend on it. A 500 or 503
// (the identity provider or the database did not answer) gives none. The
// reason is a constant of browserapp's closed set; nothing the caller or the
// identity provider sent (a state, a code, an assertion, an address, an
// error text) enters the signal.

import (
	"errors"
	"net/http"

	"golang.org/x/oauth2"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

func oidcSignInFailed(r *http.Request, reason browserapp.SignInFailureReason) {
	browserapp.RecordSignInFailure(r, browserapp.SignInPlaneOIDC, browserapp.SignInFailure{Reason: reason})
}

// oidcSignInFailedAs names the account that authenticated at the provider
// and was then refused (the zero id: none known).
func oidcSignInFailedAs(r *http.Request, reason browserapp.SignInFailureReason, userID objectids.UserID) {
	browserapp.RecordSignInFailure(r, browserapp.SignInPlaneOIDC, browserapp.SignInFailure{Reason: reason, UserID: userID})
}

func samlSignInFailed(r *http.Request, reason browserapp.SignInFailureReason) {
	browserapp.RecordSignInFailure(r, browserapp.SignInPlaneSAML, browserapp.SignInFailure{Reason: reason})
}

func samlSignInFailedAs(r *http.Request, reason browserapp.SignInFailureReason, userID objectids.UserID) {
	browserapp.RecordSignInFailure(r, browserapp.SignInPlaneSAML, browserapp.SignInFailure{Reason: reason, UserID: userID})
}

// suspendedError is errUserSuspended for an account whose id the refusal
// read: the signal's actor (the provider authenticated that person).
type suspendedError struct{ userID objectids.UserID }

func (e *suspendedError) Error() string        { return errUserSuspended.Error() }
func (e *suspendedError) Is(target error) bool { return target == errUserSuspended }

// suspendedUserID is the account a suspension refusal read, or the zero id.
func suspendedUserID(err error) objectids.UserID {
	var suspended *suspendedError
	if errors.As(err, &suspended) && suspended.userID.Valid() {
		return suspended.userID
	}
	return objectids.UserID{}
}

// codeRejected reports an authorization code exchange the identity
// provider refused (400, 401, 403: invalid_grant, invalid_client): a refusal
// of the code. Any other answer, a timeout (408) or a rate limit (429)
// included, is a dependency fault and raises no signal.
func codeRejected(err error) bool {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) || retrieve.Response == nil {
		return false
	}
	switch retrieve.Response.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return true
	}
	return false
}
