package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"errors"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	identityoidc "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/oidc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
)

type OIDCConfig struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

func OIDCConfigFromEnv() (*OIDCConfig, error) {
	issuer := os.Getenv("OIDC_ISSUER_URL")
	if issuer == "" {
		return nil, nil
	}
	cfg := &OIDCConfig{
		IssuerURL:    issuer,
		ClientID:     os.Getenv("OIDC_CLIENT_ID"),
		ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
		RedirectURI:  os.Getenv("OIDC_REDIRECT_URI"),
	}
	if cfg.ClientID == "" || cfg.RedirectURI == "" {
		return nil, fmt.Errorf("OIDC: OIDC_CLIENT_ID and OIDC_REDIRECT_URI are required when OIDC_ISSUER_URL is set")
	}
	return cfg, nil
}

// OIDCHandler serves the browser OIDC login and callback.
//
// Its CONFIGURATION is resolved per request rather than held here, so an
// operator authoring a provider on the admin page takes effect without a
// restart. See oidc_providers.go for the precedence, the cache and the one
// thing that still needs a restart.
type OIDCHandler struct {
	pool *pgxpool.Pool
	// provision replaces the account resolution of provisionUser. Nil
	// means the production step; only a test sets it, to drive the
	// callback's refusals of an account without a database.
	provision func(ctx context.Context, sub, email string) (string, error)
	secretKey string
	// previousSecrets verify (never sign) a state cookie signed before the
	// sso_session key rotated (WithPreviousSecrets).
	previousSecrets []string
	secureCookies   bool

	// sessions is the server-side session store. Nil keeps the legacy signed
	// cookie; see issueBrowserSession.
	sessions *browsersession.Manager

	// personalProjects asks for the caller's personal project at sign-in. Nil
	// is a working no-op, so a composition with no provisioner needs no branch.
	personalProjects personalproject.AsyncEnsurer

	// personalProjectWait bounds how long a successful login waits for the
	// personal project it just asked for. Zero means defaultSignInProvisionWait;
	// only a test sets it, so the production path cannot be given a wait an
	// operator did not review. See signin.go's ensurePersonalProject.
	personalProjectWait time.Duration

	// firstLogin is operator configuration applied after an assertion resolves
	// to an account. Empty unless WithFirstLoginPolicy was applied, in which
	// case this plane grants no initial administrator; an actor personal
	// access token is still issued, because that one is not a policy.
	firstLogin FirstLoginPolicy

	// providers and secretSource are the authored store. Both nil unless
	// WithProviderStore was applied, in which case only envRuntime is used.
	providers    IdentityProviderSource
	secretSource IdentitySecretSource

	// envRuntime is the fallback built from OIDC_ISSUER_URL at boot. Nil on a
	// deployment configured only through the admin page.
	envRuntime *oidcRuntime
	// envConfig is the environment provider's configuration, kept to build
	// envRuntime on first use when discovery failed at startup; envMu
	// guards both.
	envConfig *OIDCConfig
	envMu     sync.Mutex

	// envOption is the environment fallback's sign-in page entry
	// (OIDC_DISPLAY_NAME, OIDC_LOGIN_DOMAINS). Read once, with envRuntime.
	envOption LoginOption

	runtimeMu    sync.Mutex
	runtimeCache map[string]*oidcRuntime

	// egressClient is the guarded client every discovery, key-set and token
	// request uses (oidc_egress.go). NewOIDCHandler builds it from the
	// environment; a struct-literal handler builds it on first use.
	egressMu     sync.Mutex
	egressClient *http.Client

	// attempts is the begin/callback limiter (signin_attempts.go). Nil
	// unless WithAttemptLimiter attached one.
	attempts *signInAttempts

	// entraCustody turns Entra mode on (oidc_entra.go). Nil unless
	// credential governance is on; the `entra` provider marker is then
	// ignored.
	entraCustody EntraCustody

	// entraUnsettled refuses a provider marked `entra` while governance is
	// on and its custody could not be built at boot (WithEntraUnsettled).
	entraUnsettled bool

	// fresh is the fresh sign-in primitive (oidc_fresh.go). Nil: the fresh
	// route is not available. lookupFresh replaces the account lookup of the
	// fresh callback; only a test sets it.
	fresh       *freshauth.Service
	lookupFresh freshLookup
}

// NewOIDCHandler builds the handler.
//
// `cfg` MAY BE NIL. A deployment that federates through a stored provider and
// sets no OIDC environment variables is the ordinary case once the admin editor
// exists, and it must not be forced to restate its provider in the environment
// to get the routes mounted.
func NewOIDCHandler(ctx context.Context, cfg *OIDCConfig, pool *pgxpool.Pool, secretKey string) (*OIDCHandler, error) {
	// COOKIE_SECURE=false disables the Secure flag — useful for E2E stacks
	// that run over plain HTTP on localhost.
	secureCookies := os.Getenv("COOKIE_SECURE") != "false"

	handler := &OIDCHandler{
		pool:          pool,
		secretKey:     secretKey,
		secureCookies: secureCookies,
		runtimeCache:  map[string]*oidcRuntime{},
	}
	client, err := IdentityProviderHTTPClientFromEnv()
	if err != nil {
		return nil, err
	}
	handler.egressClient = client
	if cfg != nil {
		// Discovery reaches the identity provider. A provider that is down
		// at startup must not stop Main: the sealed break-glass sign-in
		// (ADR-0059 R2.7b) is the way in exactly then. The runtime is built
		// on the first sign-in instead (environmentRuntime). A configuration
		// that does not parse still stops Main (OIDCConfigFromEnv).
		handler.envConfig = cfg
		handler.envOption = oidcEnvironmentOption()
		environment, err := newOIDCRuntimeFromEnvironment(ctx, client, cfg)
		if err != nil {
			slog.ErrorContext(ctx, "OIDC: the environment provider could not be discovered at startup; "+
				"it is retried on the next sign-in", "err", err)
		} else {
			handler.envRuntime = environment
		}
	}
	return handler, nil
}

// WithSessionManager gives this plane the server-side session store, and
// WithPersonalProjectEnsurer the personal-project provisioner.
//
// Both are setters rather than constructor parameters, and both are called
// from internal/api/router.go: that is where the pool-backed manager and the
// one shared *personalproject.Ensurer exist, while this handler is built in
// cmd/elitea-main/main.go before either does.
func (h *OIDCHandler) WithSessionManager(manager *browsersession.Manager) *OIDCHandler {
	if h == nil || manager == nil {
		return h
	}
	h.sessions = manager
	return h
}

// WithPersonalProjectEnsurer is the sign-in half of the personal-project fix.
func (h *OIDCHandler) WithPersonalProjectEnsurer(ensurer personalproject.AsyncEnsurer) *OIDCHandler {
	if h == nil || ensurer == nil {
		return h
	}
	h.personalProjects = ensurer
	return h
}

// WithPersonalProjectWait replaces the bound on that wait. It exists for the
// tests that measure the bound: the production value is a constant, so a
// deployment cannot be configured into holding its login callback open.
func (h *OIDCHandler) WithPersonalProjectWait(wait time.Duration) *OIDCHandler {
	if h == nil || wait <= 0 {
		return h
	}
	h.personalProjectWait = wait
	return h
}

func (h *OIDCHandler) Login(w http.ResponseWriter, r *http.Request) {
	// Admitted before any provider resolution, cookie or redirect.
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptOIDCBegin) {
		return
	}
	runtime, err := h.runtime(r.Context())
	if err != nil {
		// The cause is logged, never returned: it names the issuer, the vault
		// entry, or the database, and this response goes to an unauthenticated
		// browser.
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}

	// A limited sign-in (ADR-0059 R1.10a): `max_age` asks the identity
	// provider for an authentication no older than the limit, and the
	// callback holds the id_token to it. See recent_authentication.go.
	limit, limited, err := requestedAuthenticationLimit(r.URL.Query())
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		return
	}
	requestedTarget := r.URL.Query().Get("target_to")
	targetTo := safeRedirectTarget(requestedTarget)
	if len(targetTo) > oidcMaxTargetBytes {
		// The target rides in the state cookie and the completion mark; one
		// longer than a cookie can carry would be dropped by the browser.
		targetTo = "/"
	}
	if limited && requestedTarget != "" && targetTo != requestedTarget {
		// The ordinary login falls back to "/" for a target it will not
		// follow. A limited sign-in is started by the console to return to
		// one page, so a target it cannot follow is the caller's error and
		// is said so, rather than silently landing somewhere else.
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, nil))
		return
	}

	rawState := make([]byte, 16)
	if _, err := rand.Read(rawState); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	stateNonce := base64.RawURLEncoding.EncodeToString(rawState)

	// The limit is bound to the SIGNED state, never read again from the
	// callback's query: a caller who could drop it there would get an
	// unlimited sign-in for a login the console asked to be limited.
	// A limited sign-in also binds the session that started it, which the
	// callback renews in place (issue 2597).
	h.dropOldestAttempts(w, r)
	stateValue := encodeBoundLoginHead(stateNonce, limit, limited, boundSessionRef(h.sessions, r, limited)) +
		"|" + targetTo

	http.SetCookie(w, &http.Cookie{
		Name:     oidcAttemptCookie(oidcStateCookie, stateValue),
		Value:    signBrowserValue(h.secretKey, stateValue),
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   300,
	})

	rawNonce := make([]byte, 16)
	if _, err := rand.Read(rawNonce); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(rawNonce)
	http.SetCookie(w, &http.Cookie{
		Name:     oidcAttemptCookie(oidcNonceCookie, stateValue),
		Value:    nonce,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   300,
	})

	// PKCE. The verifier stays in a cookie on this browser and never leaves it;
	// only its S256 challenge is sent to the identity provider. Without it, an
	// authorization code intercepted between the provider and this callback can
	// be redeemed by whoever holds it. The state cookie does not close that: it
	// proves the callback belongs to a login this server started, not that the
	// code was redeemed by the browser that started it.
	pkceVerifier := oauth2.GenerateVerifier()
	http.SetCookie(w, &http.Cookie{
		Name:     oidcAttemptCookie(oidcPKCECookie, stateValue),
		Value:    pkceVerifier,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   300,
	})

	authOptions := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(pkceVerifier)}
	authOptions = append(authOptions, runtime.entra.authOptions()...)
	// The sign-in page passes the address a person typed, so the identity
	// provider can pre-fill it (OpenID Connect Core 3.1.2.1 `login_hint`).
	if hint := loginHint(r.URL.Query().Get("login_hint")); hint != "" {
		authOptions = append(authOptions, oauth2.SetAuthURLParam("login_hint", hint))
	}
	// A credential re-consent (issue 1477) may ask for a new prompt and
	// for the claims of an Entra claims challenge.
	authOptions = append(authOptions, reconsentOptions(r, runtime.entra, limit, limited)...)
	authURL := runtime.oauth2Cfg.AuthCodeURL(stateValue, authOptions...)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// oidcAttemptCookie names the cookie one login attempt keeps for itself.
//
// THE DEFECT THIS REPLACES. The three cookies of an attempt (state, nonce, PKCE
// verifier) had one fixed name each. Two sign-ins started in one browser, which
// the single-page app does routinely (a re-authentication popup and the page,
// two tabs, a retry, a prefetched address), overwrote each other, and the
// first one to finish cleared the cookies the other still needed. The callback
// that arrived second found no cookie and answered "Sign-in could not
// continue" although the browser had sent everything it held.
//
// The name now carries a digest of the state this attempt sent to the identity
// provider, which the provider echoes on the callback. Each attempt therefore
// reads and clears only its own cookies. The digest names the cookie and
// nothing else: the value is still signed (state) or compared with the id_token
// (nonce) or redeemed at the token endpoint (PKCE verifier), so a forged or
// replayed callback is refused exactly as before. Attempts expire after five
// minutes, which bounds how many cookies a browser holds.
func oidcAttemptCookie(base, state string) string {
	sum := sha256.Sum256([]byte(state))
	return base + "_" + hex.EncodeToString(sum[:8])
}

// oidcDoneCookie marks ONE completed attempt. Callback sets it when the
// sign-in succeeded, and a repeated callback of that attempt is recognised by
// it. The mark is signed under a key derived from the sign-in secret for this
// purpose alone (oidcDoneKey), so a state cookie, which is signed under the
// secret itself, is never a valid mark and a mark is never a valid state. The
// signed value carries the time it was issued, the digest of the session the
// sign-in issued, and the attempt's state:
//
//	<unix seconds>|<session digest>|<state>
//
// so its age is signed (not only the cookie's Max-Age), the repeat is honoured
// only for the session that sign-in created (another person's live session in
// the same browser is refused), and the target comes from a state this server
// signed, never from the query alone.
const oidcDoneCookie = "oidc_done"

// oidcDoneLifetime is how long a completed attempt is remembered.
const oidcDoneLifetime = 2 * time.Minute

// oidcMaxOpenAttempts bounds the attempts one browser keeps open, and the
// completion marks it keeps. A start beyond it expires the oldest ones, so a
// burst of starts cannot grow the Cookie header without bound. The order is
// the browser's own (RFC 6265 section 5.4): a browser that lies about it, or
// sends cookies in any order, only chooses which of ITS OWN attempts to lose.
// Every check reads the signed value of the cookie it is given and never the
// order, so no check is weakened.
const oidcMaxOpenAttempts = 4

// oidcMaxTargetBytes bounds the return target a sign-in carries.
const oidcMaxTargetBytes = 512

// oidcDoneKey derives the signing key of the completion marks.
func oidcDoneKey(secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("elitea oidc completion mark v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *OIDCHandler) doneKeys() []string {
	keys := make([]string, 0, len(h.previousSecrets))
	for _, previous := range h.previousSecrets {
		keys = append(keys, oidcDoneKey(previous))
	}
	return keys
}

func sessionDigest(cookieValue string) string {
	sum := sha256.Sum256([]byte(cookieValue))
	return hex.EncodeToString(sum[:8])
}

// markAttemptDone records the completed attempt. sessionCookie is the value
// the sign-in issued, "" when none was issued (no mark is written then).
func (h *OIDCHandler) markAttemptDone(w http.ResponseWriter, state, sessionCookie string, now time.Time) {
	if sessionCookie == "" {
		return
	}
	value := strconv.FormatInt(now.Unix(), 10) + "|" + sessionDigest(sessionCookie) + "|" + state
	http.SetCookie(w, &http.Cookie{
		Name:     oidcAttemptCookie(oidcDoneCookie, state),
		Value:    signBrowserValue(oidcDoneKey(h.secretKey), value),
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(oidcDoneLifetime / time.Second),
	})
}

// dropOldestAttempts expires the cookies of the attempts this browser holds
// beyond the newest oidcMaxOpenAttempts-1, and the completion marks beyond the
// newest oidcMaxOpenAttempts-1, to make room for the one starting. The state
// cookie's name ends in the digest the nonce and verifier cookies share.
func (h *OIDCHandler) dropOldestAttempts(w http.ResponseWriter, r *http.Request) {
	h.dropOldest(w, r, oidcStateCookie, []string{oidcStateCookie, oidcNonceCookie, oidcPKCECookie})
	h.dropOldest(w, r, oidcDoneCookie, []string{oidcDoneCookie})
}

func (h *OIDCHandler) dropOldest(w http.ResponseWriter, r *http.Request, lead string, bases []string) {
	prefix := lead + "_"
	var suffixes []string
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, prefix) {
			suffixes = append(suffixes, strings.TrimPrefix(cookie.Name, prefix))
		}
	}
	for len(suffixes) > oidcMaxOpenAttempts-1 {
		for _, base := range bases {
			http.SetCookie(w, &http.Cookie{
				Name: base + "_" + suffixes[0], Value: "", Path: "/", HttpOnly: true,
				Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1,
			})
		}
		suffixes = suffixes[1:]
	}
}

// signedInTarget returns the page a repeated callback should land on, or ""
// when it must be refused. All must hold: this browser holds the completion
// mark of THIS attempt, signed for this purpose, issued within
// oidcDoneLifetime (by its signed time) and not in the future; the mark's
// state equals the callback's state; the browser presents the very session
// that sign-in issued, and it is still live. The target is the one the signed
// state carries, narrowed to a same-origin path. It exchanges nothing.
func (h *OIDCHandler) signedInTarget(r *http.Request, queryState string, now time.Time) string {
	if h.sessions == nil || queryState == "" {
		return ""
	}
	mark, err := r.Cookie(oidcAttemptCookie(oidcDoneCookie, queryState))
	if err != nil || mark.Value == "" {
		return ""
	}
	value, verified := verifyBrowserValueWith(oidcDoneKey(h.secretKey), h.doneKeys(), mark.Value)
	if !verified {
		return ""
	}
	parts := strings.SplitN(value, "|", 3)
	if len(parts) != 3 {
		return ""
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return ""
	}
	age := now.Sub(time.Unix(issued, 0))
	if age < -time.Minute || age > oidcDoneLifetime {
		return ""
	}
	if subtle.ConstantTimeCompare([]byte(parts[2]), []byte(queryState)) != 1 {
		return ""
	}
	cookie, err := r.Cookie(browsersession.CookieName)
	if err != nil || cookie.Value == "" ||
		subtle.ConstantTimeCompare([]byte(sessionDigest(cookie.Value)), []byte(parts[1])) != 1 {
		return ""
	}
	if _, err := h.sessions.Validate(r.Context(), cookie.Value); err != nil {
		return ""
	}
	return parseLoginState(parts[2]).targetTo
}

// oidcPKCECookie holds the PKCE code verifier of ONE login attempt.
//
// It is a cookie for the same reason the nonce is: this handler keeps no
// server-side login state, so the one place a per-attempt secret can live is the
// browser that started the attempt. HttpOnly keeps it out of reach of page
// script, and the five-minute lifetime bounds a stale attempt.
const oidcPKCECookie = "oidc_pkce"

// consumeCodeVerifier clears the PKCE cookie and returns its value.
//
// A MISSING verifier is not silently tolerated. The authorization request
// carried a challenge, so the token endpoint will demand the verifier; sending
// none would fail at the provider with an error about the client rather than
// about this browser's cookie.
func (h *OIDCHandler) consumeCodeVerifier(w http.ResponseWriter, r *http.Request, base string) (string, bool) {
	name := oidcAttemptCookie(base, r.URL.Query().Get("state"))
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

// oidcStateCookie holds the signed state of ONE login attempt. It carries the
// per-login nonce and the redirect target, as `<nonce>|<target_to>.<mac>`.
const oidcStateCookie = "oidc_state"

// consumeState returns the redirect target the state cookie carries, and
// reports whether that cookie belongs to THIS callback.
//
// IT SPLITS ON THE LAST ".", which is what signBrowserValue and
// verifyBrowserValue do — the MAC is hex and holds no dot, while `target_to` is
// a path the caller chose and can. This handler used to keep its own copy of
// the split, on the FIRST dot, so a target such as `/artifacts/report.v2.pdf`
// moved the boundary: the MAC was then computed over half the state and every
// such login died with "state cookie signature invalid". saml.go signs and
// verifies the same shape and has used the shared helpers since the same defect
// was fixed there.
//
// The query parameter must repeat the WHOLE signed state, which is what Login
// sent to the identity provider. That is the check that ties this callback to a
// login this server started.
func (h *OIDCHandler) consumeState(cookieValue, queryState string) (oidcLoginState, bool) {
	state, verified := verifyBrowserValueWith(h.secretKey, h.previousSecrets, cookieValue)
	if !verified {
		return oidcLoginState{}, false
	}
	if subtle.ConstantTimeCompare([]byte(state), []byte(queryState)) != 1 {
		return oidcLoginState{}, false
	}
	return parseLoginState(state), true
}

// parseLoginState reads a VERIFIED state. The target and the limit are read
// from the SIGNED value, never from the query, so a browser cannot redirect
// itself anywhere the login did not agree to, nor drop the limit the login was
// started with.
func parseLoginState(state string) oidcLoginState {
	login := oidcLoginState{targetTo: "/"}
	head := state
	if separator := strings.Index(state, "|"); separator >= 0 {
		head = state[:separator]
		login.targetTo = safeRedirectTarget(state[separator+1:])
	}
	login.limit, login.limited = decodeLoginHead(head)
	if login.limited {
		login.sessionRef = decodeLoginSessionRef(head)
	}
	return login
}

// oidcNonceCookie holds the nonce of ONE login attempt.
//
// The state cookie proves the callback belongs to a login this server started.
// It does not prove the id_token does: a token captured or replayed from
// another session verifies, carries a valid signature, and names a real
// subject. The nonce closes that gap, because the identity provider echoes it
// into the token and only the browser that started this login holds the cookie.
// OpenID Connect Core requires the provider to echo a nonce it receives.
const oidcNonceCookie = "oidc_nonce"

// consumeNonce clears the nonce cookie and reports whether the id_token echoes
// it. A missing cookie and a mismatch both fail: the token must belong to the
// login in this browser.
func (h *OIDCHandler) consumeNonce(w http.ResponseWriter, r *http.Request, base, tokenNonce string) bool {
	name := oidcAttemptCookie(base, r.URL.Query().Get("state"))
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(tokenNonce)) == 1
}

func (h *OIDCHandler) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Admitted before the code exchange and token verification.
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptOIDCCallback) {
		return
	}

	// Resolved FIRST, and from the same source Login used. A callback that
	// resolved a different provider from the login that started it would verify
	// the token against the wrong issuer.
	runtime, err := h.runtime(ctx)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}

	// A fresh sign-in (oidc_fresh.go) keeps cookies of its own; the callback
	// tells it by its state cookie, and no ordinary one is read for it.
	if freshState, fresh := freshCallbackCookie(r); fresh {
		h.freshCallback(w, r, runtime, freshState)
		return
	}

	queryState := r.URL.Query().Get("state")
	stateCookieName := oidcAttemptCookie(oidcStateCookie, queryState)
	stateCookie, err := r.Cookie(stateCookieName)
	if err != nil || stateCookie.Value == "" {
		// A second callback of a sign-in that already completed (a retry, a
		// duplicate tab, a refresh of the callback address) finds its state
		// cookie consumed. The person is signed in: send them on to the
		// target, instead of an error page about a sign-in that succeeded.
		if target := h.signedInTarget(r, queryState, time.Now()); target != "" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		// The usual cause is a host mismatch: the sign-in began on one host
		// name and the identity provider returned to another, so the browser
		// never sent the host-only state cookie. The Host is logged so an
		// operator can see it; the checks below are untouched.
		slog.Warn("OIDC: the callback carried no state cookie", "host", r.Host)
		writeMissingStateCookiePage(w)
		oidcSignInFailed(r, browserapp.SignInStateInvalid)
		return
	}

	login, ok := h.consumeState(stateCookie.Value, queryState)
	targetTo := login.targetTo
	if !ok {
		// One message for every way the state can fail. The caller is
		// unauthenticated, and which check refused it is a fact about this
		// server, not about the browser's next move.
		slog.Warn("OIDC: the state cookie does not belong to this callback")
		http.Error(w, "invalid state cookie", http.StatusBadRequest)
		oidcSignInFailed(r, browserapp.SignInStateInvalid)
		return
	}

	// Clear the cookies of THIS attempt at once, whatever happens next: a
	// callback that ends in an error (a cancelled login, a refused code) must
	// not leave its nonce and verifier behind, or abandoned attempts would
	// outlive the cap on open ones.
	for _, base := range []string{oidcStateCookie, oidcNonceCookie, oidcPKCECookie} {
		http.SetCookie(w, &http.Cookie{
			Name:     oidcAttemptCookie(base, queryState),
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			Secure:   h.secureCookies,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
		})
	}

	verified, ok := h.verifyCallback(w, r, runtime, callbackChecks{
		pkceCookie:       oidcPKCECookie,
		nonceCookie:      oidcNonceCookie,
		providerErrorURL: SignInErrorURL(targetTo),
	})
	if !ok {
		return
	}
	token, idToken, claims := verified.token, verified.idToken, verified.claims

	// A limited sign-in must prove a recent authentication; every sign-in
	// records the authentication time the provider stated. Refused BEFORE
	// any account is touched or session written, so the stored time of an
	// existing session is never moved by a refused callback.
	authenticatedAt, recent := checkAuthTime(claims.AuthTime, login, time.Now())
	if !recent {
		slog.Warn("OIDC: refused a limited sign-in without a recent authentication",
			"sub", claims.Sub, "auth_time_present", claims.AuthTime != nil,
			"max_age_seconds", int64(login.limit/time.Second))
		// Back to the sign-in page with its error and the same target, as a
		// provider error is: the per-login cookies are already cleared, and
		// a bare error page would be a dead end for the person.
		http.Redirect(w, r, SignInErrorURL(targetTo), http.StatusFound)
		oidcSignInFailed(r, browserapp.SignInAuthenticationNotRecent)
		return
	}

	// Entra mode: the issuer is one allowed tenant's, and tid and oid are
	// present. Nil runtime.entra (flag off, or a non-Entra provider) skips it.
	var entraIdentity identityoidc.EntraIdentity
	if runtime.entra != nil {
		entraIdentity, err = runtime.entra.verifyIdentity(idToken)
		if err != nil {
			slog.Error("OIDC: id_token refused by the Entra rules", "sub", claims.Sub, "reason", entraRefusalReason(err))
			http.Error(w, "id_token verification failed", http.StatusUnauthorized)
			oidcSignInFailed(r, browserapp.SignInTokenInvalid)
			return
		}
	}

	// One spelling for every comparison that follows: the account lookup, the
	// first-login grant list and the session. See normalizeAssertedEmail.
	claims.Email = normalizeAssertedEmail(claims.Email)
	if claims.Email == "" {
		slog.Error("OIDC: no email in claims", "sub", claims.Sub)
		http.Error(w, "email claim required", http.StatusBadRequest)
		oidcSignInFailed(r, browserapp.SignInEmailMissing)
		return
	}

	// An identity provider that states the address is NOT verified is refused
	// outright. The address decides which account an unlinked subject joins, so
	// an unverified one is a claim to be somebody else.
	if claims.EmailVerified != nil && !*claims.EmailVerified {
		slog.Warn("OIDC: refused an unverified email claim", "sub", claims.Sub)
		http.Error(w, "email claim is not verified", http.StatusForbidden)
		oidcSignInFailed(r, browserapp.SignInEmailUnverified)
		return
	}

	userID, err := h.provisionUser(ctx, runtime.binding, claims.Sub, claims.Email, claims.Name,
		claims.EmailVerified, runtime.requireEmailVerified, runtime.adoptSCIMUsers)
	if err != nil {
		if errors.Is(err, errUserSuspended) {
			slog.Warn("OIDC: suspended user attempted login", "email", claims.Email)
			http.Error(w, "account suspended", http.StatusForbidden)
			oidcSignInFailedAs(r, browserapp.SignInAccountSuspended, suspendedUserID(err))
			return
		}
		if errors.Is(err, errReservedAccount) {
			slog.Warn("OIDC: refused a login as the reserved break-glass account", "sub", claims.Sub,
				"provider", runtime.origin)
			http.Error(w, "this account cannot sign in through single sign-on", http.StatusForbidden)
			oidcSignInFailed(r, browserapp.SignInReservedAccount)
			return
		}
		if errors.Is(err, errIdentityConflict) {
			// The subject and the address name two different accounts, or the
			// account the address names may not be adopted by this login.
			// Only an operator can decide, so the login stops here rather
			// than picking one. Each cause gets its own answer and remedy
			// (oidcIdentityConflictMessage); only the re-created-subject
			// case names `elitea-main oidc-relink` (#1460).
			cause := identityConflictCauseOf(err)
			slog.Warn("OIDC: refused a login that names two accounts",
				"sub", claims.Sub, "cause", cause.String(), "provider", runtime.origin)
			http.Error(w, oidcIdentityConflictMessage(cause), http.StatusConflict)
			oidcSignInFailed(r, browserapp.SignInIdentityConflict)
			return
		}
		if errors.Is(err, errEmailNotVerified) {
			slog.Warn("OIDC: refused an unverified email for a new subject", "sub", claims.Sub)
			http.Error(w, "email claim is not verified", http.StatusForbidden)
			oidcSignInFailed(r, browserapp.SignInEmailUnverified)
			return
		}
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.New(faults.AuthUserProvisioningFailed, err, slog.String("provider", "oidc")))
		return
	}

	numericUserID, ok := sessionUserID(userID)
	if !ok {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.New(faults.AuthUserProvisioningFailed, nil, slog.String("provider", "oidc")))
		return
	}
	issued, replaced := issueOrStepUpBrowserSession(w, h.sessions, h.secretKey, h.secureCookies, login.sessionRef, browsersession.NewSession{
		UserID:   numericUserID,
		Email:    claims.Email,
		Provider: browsersession.ProviderOIDC,
		// The configured provider row the sign-in went through, named on
		// the session's audit rows (ADR-0058 E10.3).
		IdentityProvider: sessionIdentityProvider(runtime.binding),
		AuthenticatedAt:  authenticatedAt,
		// The statement before any skew reading: a step-up compares it.
		StatedAuthenticatedAt: statedAuthTime(claims.AuthTime),
		// No auth_time: the provider did not say when the person last
		// authenticated, and the sign-in time is not proof of it.
		AuthenticationTimeUnknown: authenticatedAt.IsZero(),
		// auth_time is the provider's statement of the authentication, so
		// a stated one is proof (shared 0264).
		AuthenticationProven: !authenticatedAt.IsZero(),
	}, r)
	if !issued {
		return
	}
	// A step-up retired the old cookie value, and the delegations held
	// under its digest can no longer be revoked by a logout: release them
	// now. The step-up's own assertion is retained under the new value.
	h.releaseReplacedSession(ctx, replaced)
	if runtime.entra != nil {
		h.retainAssertion(ctx, runtime, entraIdentity, token.AccessToken,
			issuedSessionCookie(w.Header()), numericUserID)
	}
	// The personal project this account needs before the product is usable.
	// Bounded, and it never blocks the login; see ensurePersonalProject.
	ensurePersonalProject(h.personalProjects, userID, h.personalProjectWait)

	slog.Info("OIDC login successful",
		"email", claims.Email, "user_id", userID, "provider", runtime.origin)
	h.markAttemptDone(w, queryState, issuedSessionCookie(w.Header()), time.Now())
	http.Redirect(w, r, targetTo, http.StatusFound)
}

// oidcIDClaims are the claims of a verified id_token that the sign-in reads.
type oidcIDClaims struct {
	Sub             string `json:"sub"`
	Email           string `json:"email"`
	Name            string `json:"name"`
	EmailVerified   *bool  `json:"email_verified"`
	AuthorizedParty string `json:"azp"`
	// AuthTime is OpenID Connect Core 2 `auth_time`: when the provider
	// last authenticated the person. Required when the request carried
	// `max_age`, optional otherwise.
	AuthTime *float64 `json:"auth_time"`
}

// callbackChecks is what differs between the callback of an ordinary sign-in
// and the one of a fresh sign-in (oidc_fresh.go): the names of the attempt's
// cookies, and where the browser goes when the provider ends the sign-in.
type callbackChecks struct {
	pkceCookie, nonceCookie string
	providerErrorURL        string
}

// verifiedCallback is a provider answer that passed every check of the
// callback: the code was redeemed with the browser's PKCE verifier, the
// id_token verified, its audience and authorized party are this client, and
// its nonce is the one this browser sent.
type verifiedCallback struct {
	token   *oauth2.Token
	idToken *oidc.IDToken
	claims  oidcIDClaims
}

// verifyCallback is the one copy of those checks, used by the ordinary
// callback and by the fresh sign-in. The state cookie has been verified, and
// the attempt's cookies cleared, by the caller. On failure it has written the
// answer and returns false.
func (h *OIDCHandler) verifyCallback(
	w http.ResponseWriter, r *http.Request, runtime *oidcRuntime, checks callbackChecks,
) (verifiedCallback, bool) {
	ctx := r.Context()
	code := r.URL.Query().Get("code")
	if code == "" {
		if r.URL.Query().Get("error") != "" {
			// The identity provider ended the login without a code: the person
			// cancelled, or the provider refused them. The state was verified
			// above, so this callback belongs to a login this browser started.
			// Send the browser back to the sign-in page with a generic error
			// and the same return target. The provider's own error text is
			// not echoed: it is attacker-influenced input.
			slog.Warn("OIDC: the identity provider returned an error instead of a code",
				"error", r.URL.Query().Get("error"))
			_, _ = h.consumeCodeVerifier(w, r, checks.pkceCookie)
			http.Redirect(w, r, checks.providerErrorURL, http.StatusFound)
			oidcSignInFailed(r, browserapp.SignInProviderRefused)
			return verifiedCallback{}, false
		}
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		oidcSignInFailed(r, browserapp.SignInCodeMissing)
		return verifiedCallback{}, false
	}

	codeVerifier, ok := h.consumeCodeVerifier(w, r, checks.pkceCookie)
	if !ok {
		http.Error(w, "missing PKCE verifier cookie", http.StatusBadRequest)
		oidcSignInFailed(r, browserapp.SignInStateInvalid)
		return verifiedCallback{}, false
	}

	// The token endpoint belongs to the identity provider too: the exchange
	// goes through the same guarded client as discovery.
	token, err := runtime.oauth2Cfg.Exchange(oidc.ClientContext(ctx, runtime.client), code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.New(faults.AuthSsoUnavailable, err))
		if codeRejected(err) {
			// The provider answered and refused the code (a reused, expired
			// or foreign code). An unreachable provider is a dependency
			// fault and gives no signal.
			oidcSignInFailed(r, browserapp.SignInCodeRejected)
		}
		return verifiedCallback{}, false
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.New(faults.AuthSsoUnavailable, nil))
		return verifiedCallback{}, false
	}

	idToken, err := runtime.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		slog.Error("OIDC: id_token verification failed", "err", err)
		http.Error(w, "id_token verification failed", http.StatusUnauthorized)
		oidcSignInFailed(r, browserapp.SignInTokenInvalid)
		return verifiedCallback{}, false
	}

	var claims oidcIDClaims
	if err := idToken.Claims(&claims); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.New(faults.AuthSsoUnavailable, err))
		return verifiedCallback{}, false
	}

	// A token with more than one audience must name the party it was issued
	// for, and that party must be this client. Without the check, a token this
	// client was never the subject of is accepted. The reviewed protocol
	// verifier applies the same rule (internal/infra/identity/oidc/protocol.go).
	if (len(idToken.Audience) > 1 && claims.AuthorizedParty == "") ||
		(claims.AuthorizedParty != "" && claims.AuthorizedParty != runtime.oauth2Cfg.ClientID) {
		slog.Error("OIDC: id_token authorized party is not this client", "sub", claims.Sub)
		http.Error(w, "id_token verification failed", http.StatusUnauthorized)
		oidcSignInFailed(r, browserapp.SignInTokenInvalid)
		return verifiedCallback{}, false
	}

	// The nonce binds the id_token to the browser that started this login. See
	// oidcNonceCookie.
	if !h.consumeNonce(w, r, checks.nonceCookie, idToken.Nonce) {
		slog.Error("OIDC: id_token nonce does not match the login", "sub", claims.Sub)
		http.Error(w, "id_token verification failed", http.StatusUnauthorized)
		oidcSignInFailed(r, browserapp.SignInTokenInvalid)
		return verifiedCallback{}, false
	}
	return verifiedCallback{token: token, idToken: idToken, claims: claims}, true
}

var errUserSuspended = errors.New("user account is suspended")

// errReservedAccount: the assertion names, or the subject is linked to, the
// reserved break-glass account (ADR-0059 R2.6b), which no single sign-on
// plane signs in.
var errReservedAccount = errors.New("the reserved break-glass account signs in with a sealed credential only")

// errIdentityConflict means the provider subject and the email claim name two
// different accounts, or that the account the address names may not be
// adopted by this login. The login stops; only an operator can resolve it.
// Every conflict the resolution returns is an *identityConflictError, which
// matches errIdentityConflict under errors.Is and carries the cause.
var errIdentityConflict = errors.New("provider identity conflicts with the email claim")

// identityConflictCause is why a login was refused with errIdentityConflict.
// The causes need different remedies, so the 409 must not name one remedy for
// all of them.
type identityConflictCause int

const (
	// conflictUnknown is a bare errIdentityConflict (a caller outside this
	// file). It gets the generic answer.
	conflictUnknown identityConflictCause = iota
	// conflictOIDCSubjectHeld: another OIDC subject holds the account the
	// address names. The usual cause is an identity provider that deleted
	// and re-created the user, so the user has a new `sub`. The operator
	// remedy is `elitea-main oidc-relink`.
	conflictOIDCSubjectHeld
	// conflictSAMLSubjectHeld: a SAML subject holds the account. Cross-protocol
	// adoption is refused (see joinAccountByEmail); oidc-relink does not apply.
	conflictSAMLSubjectHeld
	// conflictSCIMAdoptionRefused: the account is SCIM-provisioned and has no
	// federated link, and this provider's adopt_scim_users is off
	// (identityrepo.AdoptionGuard).
	conflictSCIMAdoptionRefused
	// conflictEmailTaken: the subject is linked, and its new address belongs
	// to a different account (reuseLinkedAccount's address repair).
	conflictEmailTaken
	// conflictConcurrentChange: the account or the link changed while the
	// login ran (a concurrent delete, or a concurrent first login of the
	// same subject). A retry decides it.
	conflictConcurrentChange
	// conflictProviderNotBound: the subject is linked, but not to this
	// provider and issuer (issue 2558). The usual cause is an edit of the
	// provider's issuer or entity id. A super_admin re-binds the links
	// (POST /api/v2/admin/identity_providers/administration/{key}/rebind).
	conflictProviderNotBound
)

func (c identityConflictCause) String() string {
	switch c {
	case conflictOIDCSubjectHeld:
		return "oidc_subject_holds_account"
	case conflictSAMLSubjectHeld:
		return "saml_subject_holds_account"
	case conflictSCIMAdoptionRefused:
		return "scim_adoption_refused"
	case conflictEmailTaken:
		return "email_held_by_another_account"
	case conflictConcurrentChange:
		return "concurrent_change"
	case conflictProviderNotBound:
		return "provider_not_bound"
	default:
		return "unknown"
	}
}

// identityConflictError is errIdentityConflict with its cause.
type identityConflictError struct {
	cause identityConflictCause
}

func newIdentityConflict(cause identityConflictCause) error {
	return &identityConflictError{cause: cause}
}

func (e *identityConflictError) Error() string {
	return errIdentityConflict.Error() + " (" + e.cause.String() + ")"
}

func (e *identityConflictError) Is(target error) bool { return target == errIdentityConflict }

// identityConflictCauseOf returns the cause err carries, conflictUnknown for
// a bare errIdentityConflict.
func identityConflictCauseOf(err error) identityConflictCause {
	var conflict *identityConflictError
	if errors.As(err, &conflict) {
		return conflict.cause
	}
	return conflictUnknown
}

// identityConflictLinkedMessage is the first sentence of the 409 for an
// account another subject holds. It is the old body, unchanged.
const identityConflictLinkedMessage = "this identity is already linked to another account"

// oidcIdentityConflictMessage is the 409 body for each cause. None names the
// other account or any of its identifiers.
func oidcIdentityConflictMessage(cause identityConflictCause) string {
	switch cause {
	case conflictOIDCSubjectHeld:
		return identityConflictLinkedMessage + ". If your identity provider re-created your user, " +
			"ask an administrator to relink your account (elitea-main oidc-relink)."
	case conflictSAMLSubjectHeld:
		return identityConflictLinkedMessage + ": the account with this email address signs in through SAML. " +
			"Sign in through that provider, or ask an administrator to resolve the conflict."
	case conflictSCIMAdoptionRefused:
		return "the account with this email address is provisioned by the directory (SCIM), " +
			"and this identity provider may not sign in to directory accounts. " +
			"An administrator can allow it with the provider's adopt_scim_users setting " +
			"(OIDC_ADOPT_SCIM_USERS for the provider configured through environment variables)."
	case conflictEmailTaken:
		return "the email address your identity provider now sends belongs to another account. " +
			"Ask an administrator to resolve the conflict."
	case conflictConcurrentChange:
		return "your account changed while you signed in. Sign in again."
	case conflictProviderNotBound:
		return providerNotBoundMessage
	default:
		return identityConflictLinkedMessage + ". Ask an administrator to resolve the conflict."
	}
}

// providerNotBoundMessage is the 409 body for conflictProviderNotBound, in
// both protocols. It names no account and no issuer.
const providerNotBoundMessage = "your account is linked to a different identity provider or issuer than " +
	"the one you signed in with. If the identity provider was changed on purpose, ask a super admin " +
	"to re-bind the existing accounts to it."

// errEmailNotVerified means a subject with no link asked to join an account by
// email alone. The identity provider did not state that the address is verified.
var errEmailNotVerified = errors.New("email claim is not verified")

// oidcRequiresVerifiedEmail reports whether an ABSENT email_verified claim is
// fatal for the email fallback.
//
// The default is OFF, and that matches the reviewed protocol verifier. Its
// RequireEmailVerified field is off unless a deployment sets it. Many identity
// providers omit the claim, so a hard requirement stops a working login. An
// explicit `"email_verified": false` is refused whatever this variable says.
// Read Callback for that rule.
//
// Keep the name as a LITERAL here. services/elitea-llm-gateway/scripts/
// env-drift-check.sh greps for a quoted name inside an os.Getenv call. A named
// constant hides the read, and the gate then reports a false green.
// deploy/helm/elitea-main/values.yaml carries the matching knob.
func oidcRequiresVerifiedEmail() bool {
	return strings.EqualFold(os.Getenv("OIDC_REQUIRE_EMAIL_VERIFIED"), "true")
}

// oidcAdoptsSCIMUsers reports whether the ENVIRONMENT-configured OIDC provider
// may adopt a SCIM-provisioned account on a first login.
//
// The default is OFF. A provider authored on the admin Authentication page
// carries its own `adopt_scim_users`; this variable stands in for it only on the
// environment fallback, which has no document. See
// identityproviders.SAMLDocument.AdoptSCIMUsers for why the default refuses.
//
// A LITERAL name, for the same env-drift-check.sh reason as above.
// deploy/helm/elitea/values.yaml carries the matching knob.
func oidcAdoptsSCIMUsers() bool {
	return strings.EqualFold(os.Getenv("OIDC_ADOPT_SCIM_USERS"), "true")
}

// verifiedEmailClaim answers the address that an `email:` entry of
// `initial_global_admins` may be compared against, and "" when there is none.
//
// THE ONLY ACCEPTED PROOF IS AN EXPLICIT `"email_verified": true`. An ABSENT
// claim is not proof, and OIDC_REQUIRE_EMAIL_VERIFIED does not make it one.
// That variable gates joinAccountByEmail — the first login of an unknown
// subject, which adopts an existing account or creates a new one — and nothing
// else. With the variable off, a subject with no `email_verified` claim still
// gets an account, so reading the variable here would report a verification
// that no component performed. An operator whose provider omits the claim names the
// login by `oidc:<sub>` instead, and reads that value off
// `GET /api/v2/social/author`.
//
// An explicit `"email_verified": false` never reaches here: Callback refuses
// the login outright.
func verifiedEmailClaim(email string, emailVerified *bool) string {
	if emailVerified == nil || !*emailVerified {
		return ""
	}
	return email
}

// provisionUser resolves the account this login belongs to.
//
// THE PROVIDER SUBJECT IS THE IDENTITY, and the email claim is only an
// attribute of it. The previous implementation had that the other way round.
// It upserted auth_core__user ON CONFLICT (email). It returned whatever id the
// address matched. It then wrote the subject link with an untargeted
// ON CONFLICT DO NOTHING. Two failures followed from it.
//
//  1. TAKEOVER. Any id_token whose email claim named an existing account handed
//     the caller a 24-hour session for that account. The subject was never read
//     back. A `provider_ref` that a different user already owned hit the UNIQUE
//     constraint. DO NOTHING then discarded the collision in silence.
//  2. ORPHANING. When an identity provider changed a person's address, the same
//     subject arrived with a new email. The upsert found no conflict, created a
//     second row, and the link insert failed on the unique provider_ref and was
//     again swallowed. The session went to the new empty row. The real account
//     became unreachable through this provider for good.
//
// The order below is the one internal/infra/identityrepo uses. Take the
// advisory lock on the subject. Look the subject up FIRST. Fall back to the
// address only for a subject that this deployment has never seen. The fallback
// also refuses an account that another OIDC subject ALREADY holds. Adoption on
// an email match alone is exactly failure 1.
func (h *OIDCHandler) provisionUser(
	ctx context.Context,
	binding identityrepo.ProviderBinding,
	sub, email, name string,
	emailVerified *bool,
	requireVerifiedEmail bool,
	adoptSCIMUsers bool,
) (string, error) {
	if h.provision != nil {
		return h.provision(ctx, sub, email)
	}
	providerRef := OIDCProviderRefPrefix + sub

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID, err := resolveProvisionedUserFor(
		ctx, tx, binding, providerRef, email, name, emailVerified, requireVerifiedEmail, adoptSCIMUsers)
	if err != nil {
		return "", err
	}
	if err := applyFirstLoginGrants(
		ctx, tx, userID, providerRef, verifiedEmailClaim(email, emailVerified), h.firstLogin,
	); err != nil {
		return "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit: %w", err)
	}
	return userID.String(), nil
}

// WithFirstLoginPolicy applies the deployment's initial-administrator list to
// this handler. See first_login.go.
func (h *OIDCHandler) WithFirstLoginPolicy(policy FirstLoginPolicy) *OIDCHandler {
	if h == nil {
		return h
	}
	h.firstLogin = FirstLoginPolicy{
		InitialGlobalAdmins: append([]string(nil), policy.InitialGlobalAdmins...),
	}
	return h
}

// resolveProvisionedUser is provisionUser inside one transaction. The split
// lets a test assert the resolution ORDER without a database. The subject
// lookup must come first. The email fallback must run only after it misses.
//
// It is resolveProvisionedUserFor with adoptSCIMUsers OFF, the safe default: a
// SCIM-provisioned account is not adopted.
func resolveProvisionedUser(
	ctx context.Context,
	tx pgx.Tx,
	binding identityrepo.ProviderBinding,
	providerRef, email, name string,
	emailVerified *bool,
	requireVerifiedEmail bool,
) (objectids.UserID, error) {
	return resolveProvisionedUserFor(ctx, tx, binding, providerRef, email, name, emailVerified, requireVerifiedEmail, false)
}

// resolveProvisionedUserFor is resolveProvisionedUser for a provider whose
// `adopt_scim_users` setting is known. See joinAccountByEmail.
//
// binding is the provider asserting the subject: its key and its configured
// issuer (identityrepo.ProviderBinding). A linked subject resolves only when
// its link is bound to this provider and issuer; see reuseLinkedAccount.
func resolveProvisionedUserFor(
	ctx context.Context,
	tx pgx.Tx,
	binding identityrepo.ProviderBinding,
	providerRef, email, name string,
	emailVerified *bool,
	requireVerifiedEmail bool,
	adoptSCIMUsers bool,
) (objectids.UserID, error) {
	if !binding.Valid() {
		return objectids.UserID{}, identityrepo.ErrInvalidBinding
	}
	// Applied here as well as at each handler, so no caller of the resolution
	// can compare an address in a spelling the directory does not store.
	email = normalizeAssertedEmail(email)
	// The reserved break-glass account signs in with a sealed credential only
	// (ADR-0059 R2.6b): an assertion of its address joins nothing, and a
	// subject linked to it resolves nothing (below).
	if adminaccess.IsReservedBreakGlassEmail(email) {
		return objectids.UserID{}, errReservedAccount
	}

	// Serializes two concurrent first logins for the same subject, so only one
	// of them creates the link. Mirrors AcquireAuthProviderAdvisoryLock.
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, providerRef,
	); err != nil {
		return objectids.UserID{}, fmt.Errorf("lock provider identity: %w", err)
	}

	userID, linked, err := reuseLinkedAccount(ctx, tx, binding, providerRef, email, name)
	if err != nil {
		return objectids.UserID{}, err
	}
	if linked {
		return userID, nil
	}
	return joinAccountByEmail(ctx, tx, binding, providerRef, email, name, emailVerified, requireVerifiedEmail, adoptSCIMUsers)
}

// reuseLinkedAccount returns the account this provider subject already owns.
//
// THE LINK MUST BE BOUND TO THIS PROVIDER AND ISSUER (issue 2558). A link is
// `oidc:<sub>` or `saml:<NameID>` and names no provider, so matching on it
// alone handed any account to whoever repointed the enabled provider at an
// identity provider they control. The match is (provider key, issuer,
// subject):
//
//   - bound to this provider and issuer: the account is resolved;
//   - bound elsewhere only, for example under the issuer this provider had
//     before an edit: refused with conflictProviderNotBound. A super_admin
//     re-binds the links on purpose (identityrepo.RebindLinks);
//   - bound nowhere: a link made before shared migration 0258 whose protocol
//     had no enabled stored provider at the upgrade. The environment provider
//     (OIDC_ISSUER_URL), which only an operator can configure, binds it here.
//     Any other provider is refused, and a super_admin binds the links with
//     the rebind route's `from_unbound`.
//
// It also REPAIRS the address on that account. This keeps an email change at
// the identity provider from orphaning the account. The subject still names the
// same row, and the row learns the new address.
func reuseLinkedAccount(
	ctx context.Context,
	tx pgx.Tx,
	binding identityrepo.ProviderBinding,
	providerRef, email, name string,
) (userID objectids.UserID, linked bool, err error) {
	var suspended, bound, boundAnywhere bool
	// A subject linked to the reserved break-glass account (ADR-0059 R2.6b)
	// reads as suspended: nothing this plane does links it, and a link written
	// any other way still signs nobody in as it.
	err = tx.QueryRow(ctx,
		`SELECT owner.id, (owner.suspended OR lower(owner.email) = '`+adminaccess.ReservedBreakGlassEmail+`'),
		        EXISTS (SELECT 1 FROM elitea_auth.identity_bindings AS binding
		                WHERE binding.provider_ref = provider.provider_ref
		                  AND binding.user_id = provider.user_id
		                  AND binding.provider_key = $2 AND binding.issuer = $3),
		        EXISTS (SELECT 1 FROM elitea_auth.identity_bindings AS binding
		                WHERE binding.provider_ref = provider.provider_ref
		                  AND binding.user_id = provider.user_id)
		 FROM auth_core__user_provider AS provider
		 JOIN auth_core__user AS owner ON owner.id = provider.user_id
		 WHERE provider.provider_ref = $1
		 FOR UPDATE OF provider, owner`,
		providerRef, binding.Key, binding.Issuer,
	).Scan(&userID, &suspended, &bound, &boundAnywhere)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, false, nil
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("read provider identity: %w", err)
	}
	switch {
	case bound:
	case !boundAnywhere && binding.Environment():
		if err := identityrepo.BindLink(ctx, tx, binding, userID, providerRef); err != nil {
			return objectids.UserID{}, false, err
		}
	case !boundAnywhere:
		// A link written by a replica of the previous release during the
		// rolling upgrade. Bound only to a provider that has not been saved
		// since 0258, so never to one repointed after it.
		adopted, err := identityrepo.BindUnboundLinkToUnchangedProvider(ctx, tx, binding, userID, providerRef)
		if err != nil {
			return objectids.UserID{}, false, err
		}
		if !adopted {
			return objectids.UserID{}, false, newIdentityConflict(conflictProviderNotBound)
		}
	default:
		return objectids.UserID{}, false, newIdentityConflict(conflictProviderNotBound)
	}
	if suspended {
		return objectids.UserID{}, false, &suspendedError{userID: userID}
	}

	// A change of CASE only is not a change of address. The stored spelling is
	// kept, so an account whose row predates normalisation does not collide
	// with a lower-case row and refuse a login that worked before.
	_, err = tx.Exec(ctx,
		`UPDATE auth_core__user
		 SET last_login = (now() AT TIME ZONE 'UTC'),
		     email = CASE WHEN lower(email) = lower($2) THEN email ELSE $2 END,
		     name = COALESCE(NULLIF(name, ''), $3)
		 WHERE id = $1`,
		userID, email, name,
	)
	var conflict *pgconn.PgError
	if errors.As(err, &conflict) && conflict.Code == "23505" {
		// A DIFFERENT account already holds this address. Writing it here would
		// need the two accounts merged, which only an operator can decide.
		return objectids.UserID{}, false, newIdentityConflict(conflictEmailTaken)
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("touch provider identity: %w", err)
	}
	return userID, true, nil
}

// FederatedRefPrefixes are the `auth_core__user_provider.provider_ref`
// namespaces THIS service writes, and the closed set joinAccountByEmail refuses
// to adopt across.
//
// Every federated login path MUST build its ref from one of these, and every
// new protocol MUST be added here in the same change. The guard is derived from
// this list rather than restating a literal, because a literal is what made the
// SAML path adoptable: the guard read `LIKE 'oidc:%'`, SAML wrote `saml:`, and
// the guard silently stopped applying to it.
//
// The set is CLOSED, and deliberately does not match "any ref containing a
// colon". The legacy runtime writes two shapes this service must keep adoptable:
//
//   - a BARE ref, the raw OIDC subject with no prefix at all
//     (legacy/plugins/auth_init/rpc/processor.py:55). A namespace-blind guard
//     refuses every legacy-created account with 409 on its first Go login.
//   - `cirro:invite:token:<token>`, written when an operator invites somebody
//     (legacy/plugins/admin/api/v2/user_invite.py:83). That is an invite
//     receipt, not a federated identity, and an invited person must be able to
//     sign in for the first time.
const (
	OIDCProviderRefPrefix = identityrepo.OIDCProviderRefPrefix
	SAMLProviderRefPrefix = identityrepo.SAMLProviderRefPrefix
)

// federatedRefPatterns is FederatedRefPrefixes as SQL LIKE patterns. It is
// identityrepo's list: the adoption guard is shared with the Form plane.
func federatedRefPatterns() []string {
	return identityrepo.FederatedRefPatterns()
}

// joinAccountByEmail handles a subject that has never signed in here. It is the
// only path on which the email claim decides anything, so it is the narrow one.
//
// An account that another FEDERATED subject already holds is never adopted, in
// either protocol and across the two. An account held only by a legacy bare ref
// or an invite receipt is adopted. This is how a person keeps one account across
// a first single-sign-on. The deployment can also demand a verified address for
// that step.
//
// CROSS-PROTOCOL ADOPTION IS REFUSED, not permitted. A deployment may run one
// OIDC and one SAML provider at once, and they may be different identity
// providers; letting an assertion from one adopt an account the other owns makes
// either one able to take over the other's accounts by asserting an address.
// The operator resolves it, which is what the 409 says.
//
// A SCIM-PROVISIONED ACCOUNT IS ADOPTED ONLY BY A PROVIDER THAT SAYS SO. An
// account with an `elitea_auth.scim_users` record and no federated link was
// created (or is managed) by the directory, and its address is the directory's
// statement about a person. Any configured provider asserting that address — a
// GitHub connector behind Dex, a social login, a SAML IdP that verifies
// nothing about the address — would otherwise take the account. So the
// adoption runs only when the asserting provider has `adopt_scim_users`
// (adoptSCIMUsers here; OIDC_ADOPT_SCIM_USERS for the environment-configured
// provider). Otherwise the login is refused with the same conflict.
func joinAccountByEmail(
	ctx context.Context,
	tx pgx.Tx,
	binding identityrepo.ProviderBinding,
	providerRef, email, name string,
	emailVerified *bool,
	requireVerifiedEmail bool,
	adoptSCIMUsers bool,
) (objectids.UserID, error) {
	if requireVerifiedEmail && (emailVerified == nil || !*emailVerified) {
		return objectids.UserID{}, errEmailNotVerified
	}

	// The address is matched WITHOUT regard to case. SCIM stores a lower-case
	// userName (scimdirectory.NormalizeUserName), the legacy runtime stored
	// what the identity provider sent, and `email` is unique only as typed. The
	// CTE picks the stored spelling of an existing account, an exact match
	// first, so the upsert below conflicts with that row instead of inserting a
	// second account for the same person.
	var userID objectids.UserID
	err := tx.QueryRow(ctx,
		`WITH existing AS (
		     SELECT email FROM auth_core__user
		     WHERE lower(email) = lower($1::text)
		     ORDER BY (email = $1::text) DESC, seq
		     LIMIT 1
		 )
		 INSERT INTO auth_core__user (id, email, name, last_login)
		 SELECT $5::uuid, COALESCE((SELECT email FROM existing), $1::text), $2, now() AT TIME ZONE 'UTC'
		 ON CONFLICT (email) DO UPDATE SET last_login = (now() AT TIME ZONE 'UTC')
		 WHERE auth_core__user.suspended = false
		   AND `+identityrepo.AdoptionGuard("auth_core__user.id", 3, 4)+`
		 RETURNING id`,
		email, name, federatedRefPatterns(), adoptSCIMUsers, objectids.New[objectids.UserID](),
	).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The address matched a row the conflict clause refused. Read which
		// reason it was, so the caller reports the right one.
		return objectids.UserID{}, refusedEmailReason(ctx, tx, email, adoptSCIMUsers)
	}
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("upsert user: %w", err)
	}

	// TARGETED on provider_ref. The untargeted form also masks the
	// (user_id, provider_ref) primary key, which hides the collision this
	// re-select exists to find.
	if _, err := tx.Exec(ctx,
		`INSERT INTO auth_core__user_provider (user_id, provider_ref)
		 VALUES ($1, $2)
		 ON CONFLICT (provider_ref) DO NOTHING`,
		userID, providerRef,
	); err != nil {
		return objectids.UserID{}, fmt.Errorf("link provider: %w", err)
	}

	// The insert above may have written nothing. Read the owner back and refuse
	// when it is not the account just resolved. With the lookup and the advisory
	// lock in front this is a race backstop, not the primary guard.
	var ownerID objectids.UserID
	if err := tx.QueryRow(ctx,
		`SELECT user_id FROM auth_core__user_provider WHERE provider_ref = $1`,
		providerRef,
	).Scan(&ownerID); err != nil {
		return objectids.UserID{}, fmt.Errorf("read linked provider: %w", err)
	}
	if ownerID != userID {
		return objectids.UserID{}, newIdentityConflict(conflictConcurrentChange)
	}
	// The new link is bound to the provider that asserted it, so only that
	// provider, under this issuer, resolves it again (reuseLinkedAccount).
	if err := identityrepo.BindLink(ctx, tx, binding, userID, providerRef); err != nil {
		return objectids.UserID{}, err
	}
	return userID, nil
}

// refusedEmailReason names why the email upsert wrote no row. The conflict
// clause refuses a suspended row and a row the adoption guard refuses
// (identityrepo.AdoptionGuard), and the caller must report the right one.
//
// A suspended account is reported as suspended. Every other outcome is a
// conflict with its cause, read in the guard's order: an OIDC subject holds
// the account, a SAML subject holds it, or it is SCIM-provisioned and this
// provider does not adopt SCIM users. A row that is gone, or that none of
// those describe any more, was changed concurrently. No answer names the
// other account.
func refusedEmailReason(ctx context.Context, tx pgx.Tx, email string, adoptSCIMUsers bool) error {
	var accountID objectids.UserID
	var suspended, oidcHeld, samlHeld, scim bool
	err := tx.QueryRow(ctx,
		`SELECT account.id, account.suspended,
		        EXISTS (SELECT 1 FROM auth_core__user_provider AS bound
		                WHERE bound.user_id = account.id AND bound.provider_ref LIKE $2::text),
		        EXISTS (SELECT 1 FROM auth_core__user_provider AS bound
		                WHERE bound.user_id = account.id AND bound.provider_ref LIKE $3::text),
		        EXISTS (SELECT 1 FROM elitea_auth.scim_users AS scim WHERE scim.user_id = account.id)
		 FROM auth_core__user AS account
		 WHERE lower(account.email) = lower($1::text)
		 ORDER BY (account.email = $1::text) DESC, account.seq
		 LIMIT 1`,
		email, OIDCProviderRefPrefix+"%", SAMLProviderRefPrefix+"%",
	).Scan(&accountID, &suspended, &oidcHeld, &samlHeld, &scim)
	switch {
	case err != nil:
		// pgx.ErrNoRows is a concurrent delete. Any other read error leaves
		// the cause unknown, and a retry is the right answer for it too.
		return newIdentityConflict(conflictConcurrentChange)
	case suspended:
		// The provider verified this email: the account is the actor of
		// the refused sign-in.
		return &suspendedError{userID: accountID}
	case oidcHeld:
		return newIdentityConflict(conflictOIDCSubjectHeld)
	case samlHeld:
		return newIdentityConflict(conflictSAMLSubjectHeld)
	case scim && !adoptSCIMUsers:
		return newIdentityConflict(conflictSCIMAdoptionRefused)
	default:
		return newIdentityConflict(conflictConcurrentChange)
	}
}

// sessionIdentityProvider is the provider key a browser session records
// (browsersession.NewSession.IdentityProvider): the configured provider row's
// key, or none for the provider configured by environment variables, which
// has no row. The key is a configuration slug, never a secret.
func sessionIdentityProvider(binding identityrepo.ProviderBinding) string {
	if binding.Environment() {
		return ""
	}
	return binding.Key
}

// WithPreviousSecrets adds the keys that still verify (never sign) a state
// cookie: the sso_session purpose's earlier keys inside their overlap window
// (internal/keys, issue 2972).
func (h *OIDCHandler) WithPreviousSecrets(previous ...string) *OIDCHandler {
	h.previousSecrets = append([]string(nil), previous...)
	return h
}

// missingStateCookiePage answers a callback that arrived without its state
// cookie. It names the next step and nothing about this server.
const missingStateCookiePage = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Sign-in could not continue</title></head>
<body>
<h1>Sign-in could not continue</h1>
<p>Your browser did not send back the cookie that this sign-in started with. This can happen when the address you opened differs from the address this deployment is configured for, or when the sign-in took too long.</p>
<p>Open the deployment at its configured address and sign in again.</p>
</body>
</html>
`

func writeMissingStateCookiePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write([]byte(missingStateCookiePage))
}
