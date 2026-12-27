package auth

// The fresh sign-in of the SAML plane (ADR-0064 §4, issue 3835).
//
//	GET /auth/saml/fresh?flow=<flow>
//
// sends an authentication request with ForceAuthn="true", so the identity
// provider asks the person again instead of answering from a session of its
// own. The ID of the request is recorded on the flow (freshauth), and the
// answer is accepted only if it is a response to THAT request (InResponseTo),
// from the same browser (the request cookie), once: the flow completes by one
// UPDATE, so a second post of the same response finds no open flow.
//
// The request cookie has a name of its own (saml_fresh_request) and a value
// signed under a key of its own, so a fresh sign-in and an ordinary one can be
// open in two tabs at once, started in either order, and neither disturbs the
// other. The ACS tells the answers apart by the RelayState the fresh request
// carries; with no RelayState it takes the answer for the fresh sign-in only
// when no ordinary request cookie is there. The flow also names the browser
// session that began it: the answer is a cross-site POST, which a Lax session
// cookie does not travel with, so the ACS first posts it again from this
// origin (the same-site hop of saml_hop.go) and reads the session there. A
// reload of the sign-in route binds a later request in place of an earlier
// one: the answer to the latest completes the flow.
//
// The response goes through the ordinary checks (the library's verification
// and assertionAcceptable). The AuthnInstant is read from the VERIFIED
// assertion and held to the flow by freshauth: present, not earlier than the
// start of the flow less 60 seconds. No browser session is created, extended
// or replaced, and no session cookie is set.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// samlFreshRequestCookie is the request cookie of a fresh sign-in.
const samlFreshRequestCookie = "saml_fresh_request"

// samlFreshRelayState marks the request of a fresh sign-in. The provider
// echoes it unsigned, so it only tells the ACS which request cookie to read;
// what the answer proves is in the assertion and the cookie.
const samlFreshRelayState = "elitea-fresh-sign-in"

// samlFreshKey derives the signing key of the fresh request cookie.
func samlFreshKey(secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("elitea saml fresh sign-in request v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *SAMLHandler) freshKeys() []string {
	keys := make([]string, 0, len(h.previousSecrets))
	for _, previous := range h.previousSecrets {
		keys = append(keys, samlFreshKey(previous))
	}
	return keys
}

// WithFreshSignIn gives this plane the fresh sign-in primitive.
func (h *SAMLHandler) WithFreshSignIn(service *freshauth.Service) *SAMLHandler {
	if h == nil || service == nil {
		return h
	}
	h.fresh = service
	return h
}

// FreshOffered reports whether this plane can serve a fresh sign-in now.
func (h *SAMLHandler) FreshOffered(ctx context.Context) bool {
	if h == nil || h.fresh == nil {
		return false
	}
	_, err := h.runtime(ctx)
	return err == nil
}

// FreshLogin answers GET /auth/saml/fresh.
func (h *SAMLHandler) FreshLogin(w http.ResponseWriter, r *http.Request) {
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptSAMLBegin) {
		return
	}
	if h.fresh == nil {
		writeFreshRefusal(w, r, freshauth.ErrNotOffered)
		return
	}
	flowID, ok := freshFlowID(r)
	if !ok {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, nil))
		return
	}
	if _, err := h.fresh.Open(r.Context(), flowID, freshauth.MethodSAML, freshSessions(r)); err != nil {
		writeFreshRefusal(w, r, err)
		return
	}
	runtime, ok := h.resolve(w, r)
	if !ok {
		return
	}
	// The request document of the ordinary login, with the same pairing of
	// NoSig and the redirect binding (see Login).
	document, err := runtime.provider.BuildAuthRequestDocumentNoSig()
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	requestID := document.Root().SelectAttrValue("ID", "")
	// On THIS request's document, never on the cached service provider, which
	// every concurrent login shares. Set before the redirect is deflated and
	// signed, so a signed request covers it.
	document.Root().CreateAttr("ForceAuthn", "true")
	authURL, err := runtime.provider.BuildAuthURLRedirect(samlFreshRelayState, document)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	// The request is recorded only now that the redirect exists, so a request
	// that was never sent cannot replace one that was. A later visit binds its
	// own request in place of the earlier one.
	if err := h.fresh.BindSAMLRequest(r.Context(), flowID, requestID); err != nil {
		writeFreshRefusal(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     samlFreshRequestCookie,
		Value:    signBrowserValue(samlFreshKey(h.secretKey), flowID.String()),
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: h.requestCookieSameSite(),
		MaxAge:   int(freshauth.FlowLifetime.Seconds()),
	})
	http.Redirect(w, r, authURL, http.StatusFound)
}

// clearFreshCookie clears the fresh request cookie, and only that one.
func (h *SAMLHandler) clearFreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     samlFreshRequestCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: h.requestCookieSameSite(),
		MaxAge:   -1,
	})
}

// freshAnswer tells whether the ACS POST answers a fresh sign-in, and for
// which flow: the fresh request cookie verifies, and the request carried the
// fresh RelayState or there is no ordinary request cookie to answer instead.
// It reads the form, which the ACS needs anyway.
func (h *SAMLHandler) freshAnswer(w http.ResponseWriter, r *http.Request) (objectids.ObjectID, bool) {
	flowID, ok := h.readFreshCookie(r)
	if !ok {
		return objectids.ObjectID{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSAMLResponseBytes)
	if err := r.ParseForm(); err != nil {
		// The fresh handler reads the form again and answers the error.
		return flowID, true
	}
	if r.PostForm.Get("RelayState") == samlFreshRelayState {
		return flowID, true
	}
	_, noOrdinary := r.Cookie(samlRequestCookie)
	return flowID, noOrdinary != nil
}

// readFreshCookie returns the flow of a fresh request cookie: one that
// verifies under the fresh key.
func (h *SAMLHandler) readFreshCookie(r *http.Request) (objectids.ObjectID, bool) {
	cookie, err := r.Cookie(samlFreshRequestCookie)
	if err != nil || cookie.Value == "" {
		return objectids.ObjectID{}, false
	}
	value, signed := verifyBrowserValueWith(samlFreshKey(h.secretKey), h.freshKeys(), cookie.Value)
	if !signed {
		return objectids.ObjectID{}, false
	}
	id, err := objectids.ParseObjectID(value)
	return id, err == nil && id.Valid()
}

// freshACS finishes a fresh sign-in on the ordinary ACS address.
func (h *SAMLHandler) freshACS(w http.ResponseWriter, r *http.Request, runtime *samlRuntime, flowID objectids.ObjectID) {
	if h.fresh == nil {
		h.clearFreshCookie(w)
		writeFreshRefusal(w, r, freshauth.ErrNotOffered)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSAMLResponseBytes)
	if err := r.ParseForm(); err != nil {
		h.clearFreshCookie(w)
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		samlSignInFailed(r, browserapp.SignInRequestInvalid)
		return
	}
	encoded := r.PostFormValue("SAMLResponse")
	if encoded == "" {
		h.clearFreshCookie(w)
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuthSamlMissingResponse, nil))
		samlSignInFailed(r, browserapp.SignInRequestInvalid)
		return
	}
	// The answer is a cross-site POST, so the session cookie (Lax) is not on
	// it. Post it again from this origin before anything is verified or
	// consumed; the fresh request cookie stays for that second POST.
	presented := freshSessions(r)
	if len(presented) == 0 && !r.PostForm.Has(samlHopField) {
		writeSameSiteHop(w, r)
		return
	}
	// Single use: from here the cookie goes, before the answer is examined.
	h.clearFreshCookie(w)
	pending, err := h.fresh.Open(r.Context(), flowID, freshauth.MethodSAML, presented)
	if err != nil {
		writeFreshRefusal(w, r, err)
		return
	}
	back := freshauth.ReturnURL(pending.ReturnTo, flowID)
	// A flow with no recorded request answers no response: an unsolicited
	// response has no InResponseTo, which an empty request would accept. The
	// flow stays open: an answer of an earlier request (a second visit of
	// the route binds a later one) must not end the sign-in of the latest.
	if pending.SAMLRequestID == "" {
		samlSignInFailed(r, browserapp.SignInStateInvalid)
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	assertion, err := h.retrieveAssertionInfo(runtime, encoded)
	if err != nil {
		slog.Error("SAML: the assertion of a fresh sign-in was refused", "err", err, "provider", runtime.origin)
		http.Error(w, "assertion verification failed", http.StatusUnauthorized)
		samlSignInFailed(r, browserapp.SignInAssertionInvalid)
		h.refuseFresh(r, flowID, freshauth.RefusedProvider)
		return
	}
	if reason, acceptable := assertionAcceptable(assertion, runtime, pending.SAMLRequestID); !acceptable {
		slog.Error("SAML: the assertion of a fresh sign-in is verified but not acceptable",
			"reason", reason, "provider", runtime.origin)
		http.Error(w, "assertion verification failed", http.StatusUnauthorized)
		samlSignInFailed(r, browserapp.SignInAssertionInvalid)
		return
	}

	userID, err := h.freshUser(r, runtime, assertion.NameID)
	if err != nil {
		if !errors.Is(err, errNoLinkedAccount) {
			httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
			return
		}
		slog.Warn("SAML: a fresh sign-in named an identity with no account that can sign in", "provider", runtime.origin)
		samlSignInFailed(r, browserapp.SignInIdentityConflict)
		h.refuseFresh(r, flowID, freshauth.RefusedOtherPerson)
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	// assertionAcceptable required the confirmation data, so it is there.
	var inResponseTo string
	if confirmation := subjectConfirmationData(assertion); confirmation != nil {
		inResponseTo = confirmation.InResponseTo
	}
	var at time.Time
	if assertion.AuthnInstant != nil {
		at = assertion.AuthnInstant.UTC()
	}
	err = h.fresh.Complete(r.Context(), freshauth.CompleteInput{
		ID: flowID, Method: freshauth.MethodSAML, UserID: userID, SessionDigest: pending.SessionDigest,
		SAMLRequestID: inResponseTo, At: at,
	})
	switch {
	case err == nil:
	case errors.Is(err, freshauth.ErrNotRecent):
		slog.Warn("SAML: refused a fresh sign-in without an authentication of this request",
			"provider", runtime.origin, "authn_instant_present", assertion.AuthnInstant != nil)
		samlSignInFailed(r, browserapp.SignInAuthenticationNotRecent)
	case errors.Is(err, freshauth.ErrWrongPerson):
		// Not attributed to the other person: they signed in as themselves.
		slog.Warn("SAML: another person signed in on a fresh sign-in", "provider", runtime.origin)
		samlSignInFailed(r, browserapp.SignInIdentityConflict)
	case errors.Is(err, freshauth.ErrUnbound):
		samlSignInFailed(r, browserapp.SignInAssertionInvalid)
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired), errors.Is(err, freshauth.ErrWrongSession):
		writeFreshRefusal(w, r, err)
		return
	default:
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	http.Redirect(w, r, back, http.StatusFound)
}

func (h *SAMLHandler) freshUser(r *http.Request, runtime *samlRuntime, nameID string) (objectids.UserID, error) {
	providerRef := SAMLProviderRefPrefix + nameID
	if h.lookupFresh != nil {
		return h.lookupFresh(r.Context(), runtime.binding, providerRef)
	}
	return lookupLinkedUser(r.Context(), h.pool, runtime.binding, providerRef)
}

func (h *SAMLHandler) refuseFresh(r *http.Request, id objectids.ObjectID, reason freshauth.Refusal) {
	if err := h.fresh.Refuse(r.Context(), id, reason); err != nil {
		slog.ErrorContext(r.Context(), "SAML: could not close a refused fresh sign-in", "err", err)
	}
}
