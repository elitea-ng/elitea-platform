package auth

// The fresh sign-in of the OpenID Connect plane (ADR-0064 §4, issue 3835).
//
//	GET /auth/oidc/fresh?flow=<flow>
//
// starts a sign-in for a flow of the freshauth primitive. The request to the
// provider carries prompt=login and max_age=0, fixed here: nothing in the
// query of this route reaches either. The provider answers on the ordinary
// callback, and that callback tells a fresh sign-in by its OWN state cookie
// (oidc_fresh_state_<digest>): the cookies of a fresh attempt have names
// of their own and are signed under a key of their own, so neither kind can
// stand in for the other, and a replica that does not know this route finds no
// ordinary state cookie and refuses.
//
// The callback applies the checks of the ordinary one (verifyCallback: state,
// PKCE, the id_token, the audience and authorized party, the nonce) and the
// Entra rules. Then it asks whose identity was verified, without provisioning
// anyone (lookupLinkedUser), and hands the person and the id_token's
// auth_time to freshauth, which holds them to the flow: the same person, an
// auth_time that is present and not earlier than the start of the flow less
// 60 seconds. Nothing here creates, extends or replaces a browser session,
// and no session cookie is set. The browser is sent back to the return path
// of the flow, whatever the outcome; the caller learns the outcome from
// freshauth.Service.Consume.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// The cookies of a fresh attempt. Their names carry the digest of the state,
// as the ordinary attempt's do.
const (
	oidcFreshStateCookie = "oidc_fresh_state"
	oidcFreshNonceCookie = "oidc_fresh_nonce"
	oidcFreshPKCECookie  = "oidc_fresh_pkce"
)

// oidcFreshKey derives the signing key of the fresh attempt's state, so a
// value signed for an ordinary sign-in never verifies as one.
func oidcFreshKey(secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("elitea oidc fresh sign-in state v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *OIDCHandler) freshKeys() []string {
	keys := make([]string, 0, len(h.previousSecrets))
	for _, previous := range h.previousSecrets {
		keys = append(keys, oidcFreshKey(previous))
	}
	return keys
}

// WithFreshSignIn gives this plane the fresh sign-in primitive. Without it the
// fresh route answers that the sign-in is not available.
func (h *OIDCHandler) WithFreshSignIn(service *freshauth.Service) *OIDCHandler {
	if h == nil || service == nil {
		return h
	}
	h.fresh = service
	return h
}

// FreshOffered reports whether this plane can serve a fresh sign-in now: the
// primitive is attached and a provider is usable.
func (h *OIDCHandler) FreshOffered(ctx context.Context) bool {
	if h == nil || h.fresh == nil {
		return false
	}
	_, err := h.runtime(ctx)
	return err == nil
}

// freshSessions are the sessions this request presents: the single sign-on
// session cookie. (The Form plane's session is read by the Form route, which
// presents its own as well.)
func freshSessions(r *http.Request) []string {
	return freshauth.PresentedSessions(r, browsersession.CookieName)
}

// freshFlowID reads the flow of the query.
func freshFlowID(r *http.Request) (objectids.ObjectID, bool) {
	id, err := objectids.ParseObjectID(r.URL.Query().Get(freshauth.FlowParam))
	return id, err == nil && id.Valid()
}

// writeFreshRefusal answers a request for a flow that cannot be served.
func writeFreshRefusal(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, freshauth.ErrNotOffered) || errors.Is(err, freshauth.ErrFormRefused) {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthFreshSignInUnavailable, err))
		return
	}
	if errors.Is(err, freshauth.ErrFlowUnknown) || errors.Is(err, freshauth.ErrFlowExpired) {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		return
	}
	if errors.Is(err, freshauth.ErrWrongSession) {
		// The browser is not the one that began the flow.
		httperr.Write(w, r, slog.Default(), http.StatusForbidden, faults.New(faults.ApiForbidden, err))
		return
	}
	httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
}

// FreshLogin answers GET /auth/oidc/fresh.
func (h *OIDCHandler) FreshLogin(w http.ResponseWriter, r *http.Request) {
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptOIDCBegin) {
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
	if _, err := h.fresh.Open(r.Context(), flowID, freshauth.MethodOIDC, freshSessions(r)); err != nil {
		writeFreshRefusal(w, r, err)
		return
	}
	runtime, err := h.runtime(r.Context())
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}

	rawState := make([]byte, 16)
	rawNonce := make([]byte, 16)
	if _, err := rand.Read(rawState); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	if _, err := rand.Read(rawNonce); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(rawNonce)
	// The state names the flow, so the callback reads it from a value this
	// server signed and never from the query.
	stateValue := base64.RawURLEncoding.EncodeToString(rawState) + "|" + flowID.String()
	pkceVerifier := oauth2.GenerateVerifier()

	h.dropOldest(w, r, oidcFreshStateCookie, []string{oidcFreshStateCookie, oidcFreshNonceCookie, oidcFreshPKCECookie})
	attempt := map[string]string{
		oidcFreshStateCookie: signBrowserValue(oidcFreshKey(h.secretKey), stateValue),
		oidcFreshNonceCookie: nonce,
		oidcFreshPKCECookie:  pkceVerifier,
	}
	for base, value := range attempt {
		http.SetCookie(w, &http.Cookie{
			Name:     oidcAttemptCookie(base, stateValue),
			Value:    value,
			Path:     "/",
			HttpOnly: true,
			Secure:   h.secureCookies,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   int(freshauth.FlowLifetime.Seconds()),
		})
	}

	options := []oauth2.AuthCodeOption{
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(pkceVerifier),
		// The two requests of the primitive. Fixed: no query parameter of
		// this route reaches either.
		oauth2.SetAuthURLParam("prompt", "login"),
		oauth2.SetAuthURLParam("max_age", "0"),
	}
	options = append(options, runtime.entra.authOptions()...)
	http.Redirect(w, r, runtime.oauth2Cfg.AuthCodeURL(stateValue, options...), http.StatusFound)
}

// consumeFreshState verifies the fresh state cookie against the state the
// provider echoed, and reads the flow from it.
func (h *OIDCHandler) consumeFreshState(cookieValue, queryState string) (objectids.ObjectID, bool) {
	state, verified := verifyBrowserValueWith(oidcFreshKey(h.secretKey), h.freshKeys(), cookieValue)
	if !verified || subtle.ConstantTimeCompare([]byte(state), []byte(queryState)) != 1 {
		return objectids.ObjectID{}, false
	}
	separator := strings.LastIndex(state, "|")
	if separator < 0 {
		return objectids.ObjectID{}, false
	}
	id, err := objectids.ParseObjectID(state[separator+1:])
	return id, err == nil && id.Valid()
}

// freshCallbackCookie is the fresh state cookie of this callback, if the
// browser sent one.
func freshCallbackCookie(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(oidcAttemptCookie(oidcFreshStateCookie, r.URL.Query().Get("state")))
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

// freshCallback finishes a fresh sign-in on the ordinary callback address.
func (h *OIDCHandler) freshCallback(w http.ResponseWriter, r *http.Request, runtime *oidcRuntime, stateCookie string) {
	ctx := r.Context()
	queryState := r.URL.Query().Get("state")
	flowID, ok := h.consumeFreshState(stateCookie, queryState)
	// The cookies of THIS attempt go at once, whatever happens next.
	for _, base := range []string{oidcFreshStateCookie, oidcFreshNonceCookie, oidcFreshPKCECookie} {
		http.SetCookie(w, &http.Cookie{
			Name: oidcAttemptCookie(base, queryState), Value: "", Path: "/", HttpOnly: true,
			Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1,
		})
	}
	if !ok {
		slog.Warn("OIDC: the fresh sign-in state cookie does not belong to this callback")
		http.Error(w, "invalid state cookie", http.StatusBadRequest)
		oidcSignInFailed(r, browserapp.SignInStateInvalid)
		return
	}
	if h.fresh == nil {
		writeFreshRefusal(w, r, freshauth.ErrNotOffered)
		return
	}
	pending, err := h.fresh.Open(ctx, flowID, freshauth.MethodOIDC, freshSessions(r))
	if err != nil {
		writeFreshRefusal(w, r, err)
		return
	}
	back := freshauth.ReturnURL(pending.ReturnTo, flowID)

	verified, ok := h.verifyCallback(w, r, runtime, callbackChecks{
		pkceCookie:       oidcFreshPKCECookie,
		nonceCookie:      oidcFreshNonceCookie,
		providerErrorURL: back,
	})
	if !ok {
		h.refuseFresh(r, flowID, freshauth.RefusedProvider)
		return
	}
	claims := verified.claims
	if runtime.entra != nil {
		if _, err := runtime.entra.verifyIdentity(verified.idToken); err != nil {
			slog.Error("OIDC: id_token refused by the Entra rules in a fresh sign-in", "sub", claims.Sub)
			http.Error(w, "id_token verification failed", http.StatusUnauthorized)
			oidcSignInFailed(r, browserapp.SignInTokenInvalid)
			h.refuseFresh(r, flowID, freshauth.RefusedProvider)
			return
		}
	}

	userID, err := h.freshUser(r, runtime, claims.Sub)
	if err != nil {
		// Whose identity this is could not be decided to be a person who can
		// sign in again: not the same person, or the database did not answer.
		if !errors.Is(err, errNoLinkedAccount) {
			httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
			return
		}
		slog.Warn("OIDC: a fresh sign-in named an identity with no account that can sign in", "provider", runtime.origin)
		oidcSignInFailed(r, browserapp.SignInIdentityConflict)
		h.refuseFresh(r, flowID, freshauth.RefusedOtherPerson)
		http.Redirect(w, r, back, http.StatusFound)
		return
	}

	err = h.fresh.Complete(ctx, freshauth.CompleteInput{
		ID: flowID, Method: freshauth.MethodOIDC, UserID: userID, SessionDigest: pending.SessionDigest,
		At: statedAuthTime(claims.AuthTime),
	})
	switch {
	case err == nil:
	case errors.Is(err, freshauth.ErrNotRecent):
		slog.Warn("OIDC: refused a fresh sign-in without an authentication of this request",
			"provider", runtime.origin, "auth_time_present", claims.AuthTime != nil)
		oidcSignInFailed(r, browserapp.SignInAuthenticationNotRecent)
	case errors.Is(err, freshauth.ErrWrongPerson):
		// Not attributed to the other person: they signed in as themselves,
		// and a refusal of THIS flow is no failure of theirs.
		slog.Warn("OIDC: another person signed in on a fresh sign-in", "provider", runtime.origin)
		oidcSignInFailed(r, browserapp.SignInIdentityConflict)
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired), errors.Is(err, freshauth.ErrWrongSession):
		writeFreshRefusal(w, r, err)
		return
	default:
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	http.Redirect(w, r, back, http.StatusFound)
}

// freshUser answers the account the verified subject is linked to.
func (h *OIDCHandler) freshUser(r *http.Request, runtime *oidcRuntime, sub string) (objectids.UserID, error) {
	providerRef := OIDCProviderRefPrefix + sub
	if h.lookupFresh != nil {
		return h.lookupFresh(r.Context(), runtime.binding, providerRef)
	}
	return lookupLinkedUser(r.Context(), h.pool, runtime.binding, providerRef)
}

// refuseFresh closes a flow whose sign-in did not complete. A failure to
// write it is logged: the flow then ends by its own time.
func (h *OIDCHandler) refuseFresh(r *http.Request, id objectids.ObjectID, reason freshauth.Refusal) {
	if err := h.fresh.Refuse(r.Context(), id, reason); err != nil {
		slog.ErrorContext(r.Context(), "OIDC: could not close a refused fresh sign-in", "err", err)
	}
}

// freshLookup is the test seam of freshUser.
type freshLookup func(ctx context.Context, binding identityrepo.ProviderBinding, providerRef string) (objectids.UserID, error)
