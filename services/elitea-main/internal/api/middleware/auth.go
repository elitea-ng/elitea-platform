package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
)

// TokenValidator validates a token string and returns the authenticated user.
type TokenValidator interface {
	ValidateToken(ctx context.Context, token string) (auth.User, error)
}

// PrincipalValidator checks mutable account state after credentials have been
// validated, including signed sessions.
type PrincipalValidator interface {
	ValidatePrincipal(ctx context.Context, principal auth.User) (auth.User, error)
}

// FormSessionAuthenticator resolves the Form plane's own browser session: the
// opaque cookie /auth/form/authorize sets (`cookie.name` in the auth
// document, `elitea_browser_auth` in every shipped one).
//
// It replaces the X-Auth-* edge projection (#1359). That cookie used to reach
// elitea-main only as headers an authenticating edge copied from
// /internal/auth/main, so a Form sign-in authenticated nothing behind an edge
// that ran no ForwardAuth — which, by the end, was every edge this repository
// shipped. elitea-main now reads the session itself, and no header a caller or
// an edge sets is ever an identity.
//
// The answer is one of three: a principal; ErrFormSessionAbsent (no Form
// cookie on the request, so another source decides); ErrFormSessionRejected
// (a cookie this deployment does not accept: malformed, unknown, expired,
// signed out, or a Form session while Form sign-in is off). Any other error
// means the session store did not answer.
type FormSessionAuthenticator interface {
	AuthenticateFormSession(*http.Request) (auth.User, error)
}

var (
	// ErrFormSessionAbsent reports a request that carries no Form cookie.
	ErrFormSessionAbsent = errors.New("no form session cookie on the request")
	// ErrFormSessionRejected reports a Form cookie that names no live
	// session of an active user.
	ErrFormSessionRejected = errors.New("form session rejected")
)

// BrowserSessionValidator resolves the SERVER-SIDE browser session a cookie
// names, and refuses one that is revoked, expired or idle.
//
// It is declared at the consumer because this is the only thing the middleware
// needs from *browsersession.Manager: one read that either yields a principal
// or names why it did not. A nil value keeps the pre-0117 behaviour, where the
// cookie was the whole credential.
type BrowserSessionValidator interface {
	Validate(ctx context.Context, cookieValue string) (browsersession.Session, error)
}

type AuthConfig struct {
	// Validator reads a credential back and yields the principal it names.
	// It is the ONLY token validator now: #383 deleted the legacy Redis-RPC
	// client that used to fill in when this field was nil, so a nil Validator
	// admits no bearer or API-key credential at all.
	Validator          TokenValidator
	PrincipalValidator PrincipalValidator
	// FormSessions reads the Form plane's browser session cookie. Nil (every
	// deployment without an auth document) reads no Form cookie at all.
	FormSessions  FormSessionAuthenticator
	SessionSecret string // HMAC key for session cookies
	// SessionSecretPrevious are the keys that still verify (never sign) a
	// legacy session cookie: the sso_session purpose's earlier keys inside
	// their overlap window (internal/keys, issue 2972).
	SessionSecretPrevious []string
	// SessionStore validates the server-side session an `elitea_session`
	// cookie names (migrations/shared/0117). Nil means this deployment issues
	// only the legacy signed cookie, which is what every deployment did before
	// this field existed.
	SessionStore BrowserSessionValidator
	// RejectLegacySessionCookies refuses the pre-0117 signed cookie outright.
	//
	// browsersession.PolicyFromEnv sets it TRUE unless the operator sets
	// ELITEA_SESSION_REJECT_LEGACY_COOKIES=false (issue 2962): the signed
	// cookie is a credential anybody with APPLICATION_SECRET_KEY can make. A
	// deployment with no session store (no database) composes no policy and
	// keeps the legacy reader, because it has no other browser credential.
	RejectLegacySessionCookies bool
	// RunTokens admits a governed run's run token (#1461) for the one
	// audience this route group serves. Only the /llm group and the worker's
	// artifact routes set it. Everywhere else such a token is refused with
	// 403 before any validator runs.
	RunTokens *RunTokenScope
	// InternalOBO admits eio1. internal OBO run tokens exclusively on the
	// MCP runtime route group. Nil rejects eio1. with 403 everywhere else.
	InternalOBO *InternalOBOScope
	// Resources admits the access tokens of the coding resources (the project
	// MCP server and the model endpoint) on this route group, each only at its
	// own resource (auth_resource.go). Nil refuses them with 403 before any
	// handler runs, as everywhere else.
	Resources *ResourceTokens
}

// Auth authenticates every request against exactly five credential sources:
// the sealed break-glass session cookie (on the administration surface only,
// auth_sealed.go), the Form session cookie, API key, bearer token, and the
// `elitea_session` cookie. There is no sixth source and no configuration that
// yields a principal without a credential.
//
// No request HEADER is an identity. The X-Auth-* projection an authenticating
// edge used to copy from /internal/auth/main was the last one, and it is gone
// (#1359): the Form session it carried is read here, from the cookie itself.
//
// In particular there is no environment-variable bypass. The former
// AUTH_DEV_MODE flag injected an admin principal impersonating database user 1
// for any request — including one carrying an Authorization header, since the
// bypass ran before token validation — and skipped PrincipalValidator
// entirely. Its two documented guards were both illusory: the "enforced at
// startup in main.go" mutual exclusion never existed, and the
// `cfg.SessionSecret == ""` conjunct was evaluated per AuthConfig, leaving it
// open for the 16 of 21 configs in main.go that never set SessionSecret. See
// ADR-0017. Development and CI authenticate through the mock OIDC provider;
// tests inject a stub TokenValidator via RouterConfig.
//
// There is likewise no trusted-proxy header source. A second forwarded-identity
// path accepted X-Auth-Type/X-Auth-Id on one proof: RemoteAddr fell inside
// TrustedProxyCIDRs. That path called serveAuthenticated directly, so
// PrincipalValidator never ran on it.
//
// A deactivated user who kept access was the smaller failure. The headers were
// the whole credential. The compose edge of the time removed no inbound
// X-Auth-* header. No composition root set the CIDR list, so the TRUSTED_PROXY_CIDRS
// environment variable was the only switch. An operator who set that variable
// to the ingress range gave every anonymous caller any user ID.
//
// validatePrincipal does not correct that failure. The validator confirms that
// the claimed user is active. It does not confirm that the caller may claim
// that user (#390). browserauth.TrustedProxyConfig is a different boundary. It
// reads the auth configuration file, and this change does not affect it.
func Auth(cfg AuthConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A read the process runs for a person of the administration MCP
			// endpoint (auth.ContextWithInProcessPrincipal): no network
			// request can carry it, and it reads no header and no cookie.
			if person, ok := auth.InProcessPrincipal(r.Context()); ok {
				if _, err := validatePrincipal(r.Context(), cfg, person); err != nil {
					writeInactivePrincipal(w)
					return
				}
				serveAuthenticated(next, w, withReauthenticationLimit(r, cfg.SessionStore), person, auth.AuthenticationSourceToken)
				return
			}
			// The recent-authentication limit of the composed session
			// manager, for RecentAuthentication on the routes behind this.
			r = withReauthenticationLimit(r, cfg.SessionStore)
			// The sealed break-glass session (ADR-0059 R2.7a) comes before
			// every cookie, and like them only when the request names no
			// explicit credential. It is read on the administration surface
			// only; anywhere else its cookie is no credential at all.
			if r.Header.Get("X-API-Key") == "" && r.Header.Get("Authorization") == "" {
				if serveSealedSession(next, w, r, cfg) {
					return
				}
			}
			// The Form session holds the slot the forwarded identity held:
			// first. It runs only when the request names no explicit
			// credential, which is the order the forward-auth kernel applied
			// (an Authorization or X-API-Key credential was decided before the
			// browser session was read), so a program's bearer is never
			// overruled by a stale cookie in the same jar.
			if cfg.FormSessions != nil && r.Header.Get("X-API-Key") == "" && r.Header.Get("Authorization") == "" {
				user, err := cfg.FormSessions.AuthenticateFormSession(r)
				switch {
				case err == nil:
					// What the Form session row says about the authentication
					// (ADR-0059 R1.10b), carried past validation: a validator
					// that rebuilds the principal does not carry it.
					formSession := user
					user, err = validatePrincipal(r.Context(), cfg, user)
					if err != nil {
						writePrincipalRefusal(w, r, sourceFormSession, formSession, err)
						return
					}
					user.BrowserSessionProvider = formSession.BrowserSessionProvider
					user.BrowserSessionAuthenticatedAt = formSession.BrowserSessionAuthenticatedAt
					user.BrowserSessionAuthenticationProven = formSession.BrowserSessionAuthenticationProven
					// The Form row's reference (shared 0266) and the kind:
					// the credential decides the administration set and is
					// what an elevation binds to (ADR-0059 R1.2a).
					user.BrowserSessionRef = formSession.BrowserSessionRef
					user.CredentialKind = auth.CredentialKindForm
					// A COOKIE authenticated this request, so it is a session
					// principal: BrowserWriteOrigin's cross-site write check
					// and the browser-only routes treat it exactly like the
					// `elitea_session` cookie.
					serveAuthenticated(next, w, r, user, auth.AuthenticationSourceSession)
					return
				case errors.Is(err, ErrFormSessionAbsent):
				case errors.Is(err, ErrFormSessionRejected):
					// A stale Form cookie must not lock out a browser that has
					// since signed in through single sign-on: the
					// `elitea_session` cookie below still decides. Without one,
					// the stale cookie is the request's only credential.
					if _, cookieErr := r.Cookie(browsersession.CookieName); cookieErr != nil {
						writeCredentialRefusal(w, r, sourceFormSession, reasonFormSessionRejected)
						return
					}
				default:
					// The store did not ANSWER, which says nothing about the
					// caller: 503, as for the server-side session store below.
					logCredentialRefusal(r, sourceFormSession, reasonServerSessionUnreadable)
					slog.ErrorContext(r.Context(), "the Form session store could not be read", "err", err)
					w.Header().Set("Retry-After", "5")
					writeJSONError(w, http.StatusServiceUnavailable,
						"server_error", "session_store_unavailable", "session store unavailable")
					return
				}
			}

			// X-API-Key header (legacy client compatibility)
			if apiKey := r.Header.Get("X-API-Key"); apiKey != "" {
				if runtoken.HasPrefix(apiKey) {
					serveRunToken(next, w, r, cfg, sourceAPIKey, apiKey)
					return
				}
				if hasInternalOBOPrefix(apiKey) {
					serveInternalOBOToken(next, w, r, cfg, sourceAPIKey, apiKey)
					return
				}
				user, err := validateToken(r.Context(), cfg, apiKey)
				if err != nil {
					writeTokenRefusal(w, r, sourceAPIKey, cfg, err)
					return
				}
				if refuseMCPToken(w, r, user) {
					return
				}
				kind := bearerCredentialKind(user)
				claimed := user
				user, err = validatePrincipal(r.Context(), cfg, user)
				if err != nil {
					writePrincipalRefusal(w, r, sourceAPIKey, claimed, err)
					return
				}
				user.CredentialKind = kind
				serveAuthenticated(next, w, r, user, auth.AuthenticationSourceAPIKey)
				return
			}

			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				// Try session cookie (set by OIDC/form login)
				var refusal string
				cookie, cookieErr := r.Cookie("elitea_session")
				switch {
				case cookieErr != nil:
					// No header and no cookie of ours. `cookie_count` below
					// says whether the browser sent any cookie at all.
					refusal = reasonNoCredential
				case cfg.SessionStore != nil && browsersession.LooksServerSide(cookie.Value):
					// A server-side session identifier. The prefix decides
					// which reader runs, and the two formats cannot collide:
					// see browsersession.LooksServerSide.
					session, sessionErr := cfg.SessionStore.Validate(r.Context(), cookie.Value)
					if sessionErr == nil {
						user, validationErr := validatePrincipal(r.Context(), cfg, session.User())
						if validationErr != nil {
							writePrincipalRefusal(w, r, sourceSession, session.User(), validationErr)
							return
						}
						// From the row, after validation: a validator that
						// rebuilds the principal does not carry it.
						user.BrowserSessionRef = session.Ref
						user.BrowserSessionAuthenticatedAt = session.AuthenticatedAt
						user.BrowserSessionProvider = session.Provider
						user.BrowserSessionAuthenticationProven = session.AuthenticationProven
						user.CredentialKind = auth.CredentialKindSession
						serveAuthenticated(next, w, r, user, auth.AuthenticationSourceSession)
						return
					}
					reason, classified := serverSessionRefusal(sessionErr)
					if !classified {
						// The store did not ANSWER. Nothing about this session
						// was read, so this is a dependency fault and not a
						// statement that the caller is signed out. A 401 here
						// signs out every browser for as long as the database
						// is unreachable, which is the failure shape the
						// principal-validation path already refuses to repeat.
						logCredentialRefusal(r, sourceSession, reason)
						slog.ErrorContext(r.Context(),
							"the browser session store could not be read", "err", sessionErr)
						w.Header().Set("Retry-After", "5")
						writeJSONError(w, http.StatusServiceUnavailable,
							"server_error", "session_store_unavailable", "session store unavailable")
						return
					}
					refusal = reason
				case cfg.RejectLegacySessionCookies:
					// The operator chose to end the legacy window. The cookie
					// is a shape this deployment no longer accepts, not a
					// missing credential, so it gets its own reason.
					refusal = reasonLegacySessionRejected
				case cfg.SessionSecret == "":
					refusal = reasonSessionSecretAbsent
				default:
					user, cookieRefusal, ok := verifySessionCookieWith(cookie.Value, cfg.SessionSecret, cfg.SessionSecretPrevious)
					if ok {
						claimed := user
						user, validationErr := validatePrincipal(r.Context(), cfg, user)
						if validationErr != nil {
							writePrincipalRefusal(w, r, sourceSession, claimed, validationErr)
							return
						}
						// The legacy signed cookie: a browser session with no
						// server-side row, so no reference and no elevation.
						user.CredentialKind = auth.CredentialKindSession
						user.BrowserSessionRef = 0
						serveAuthenticated(next, w, r, user, auth.AuthenticationSourceSession)
						return
					}
					refusal = cookieRefusal
				}
				writeCredentialRefusal(w, r, sourceSession, refusal)
				return
			}

			var token string
			if strings.HasPrefix(authHeader, "Bearer ") {
				token = strings.TrimPrefix(authHeader, "Bearer ")
				// Only the Bearer scheme carries a resource token: neither
				// X-API-Key nor Basic can.
				if serveResourceToken(next, w, r, cfg, token) {
					return
				}
			} else if strings.HasPrefix(authHeader, "Basic ") {
				decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authHeader, "Basic "))
				if err != nil {
					writeCredentialRefusal(w, r, sourceToken, reasonAuthorizationHeaderMalformed)
					return
				}
				parts := strings.SplitN(string(decoded), ":", 2)
				token = parts[0]
			} else {
				writeCredentialRefusal(w, r, sourceToken, reasonAuthorizationSchemeUnsupported)
				return
			}

			if runtoken.HasPrefix(token) {
				serveRunToken(next, w, r, cfg, sourceToken, token)
				return
			}
			if hasInternalOBOPrefix(token) {
				serveInternalOBOToken(next, w, r, cfg, sourceToken, token)
				return
			}
			user, err := validateToken(r.Context(), cfg, token)
			if err != nil {
				writeTokenRefusal(w, r, sourceToken, cfg, err)
				return
			}
			if refuseMCPToken(w, r, user) {
				return
			}

			kind := bearerCredentialKind(user)
			claimed := user
			user, err = validatePrincipal(r.Context(), cfg, user)
			if err != nil {
				writePrincipalRefusal(w, r, sourceToken, claimed, err)
				return
			}
			user.CredentialKind = kind
			serveAuthenticated(next, w, r, user, auth.AuthenticationSourceToken)
		})
	}
}

// refuseMCPToken refuses an admin MCP token on the general token paths, the
// `X-API-Key` header and the bearer header alike (ADR-0064 decision 4): it
// opens the admin MCP endpoint only, which authenticates it on its own. The
// legacy header carries no audience, so without this a leaked token would act
// as the person on every non-administration route. It answers true when it
// wrote the refusal.
func refuseMCPToken(w http.ResponseWriter, r *http.Request, user auth.User) bool {
	if user.CredentialKind != auth.CredentialKindMCP {
		return false
	}
	writeMCPTokenRefusal(w, r)
	return true
}

// writeMCPTokenRefusal answers a token of an MCP client on a route it was not
// issued for: 403, because the credential is what it says and a refresh
// changes nothing.
func writeMCPTokenRefusal(w http.ResponseWriter, r *http.Request) {
	slog.WarnContext(r.Context(), "an MCP client token was sent to a route it was not issued for",
		"code", string(faults.AuthMcpTokenNotAccepted), "method", r.Method, "path", r.URL.Path)
	writeJSONError(w, http.StatusForbidden, "forbidden", string(faults.AuthMcpTokenNotAccepted),
		faults.AuthMcpTokenNotAccepted.Sentence())
}

// jsonError is the OpenAI-shaped nested error envelope mandated by spec §2.5:
// {"error":{"message","type","code"}}.
type jsonError struct {
	Error jsonErrorFields `json:"error"`
}

type jsonErrorFields struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

// writeJSONError writes a spec §2.5 nested JSON error body with
// Content-Type: application/json, replacing the flat text/plain bodies
// http.Error produces. Used by both this file and project.go.
func writeJSONError(w http.ResponseWriter, status int, errType, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(jsonError{Error: jsonErrorFields{Message: message, Type: errType, Code: code}})
}

// errPrincipalValidatorAbsent reports a deployment that composed no validator.
//
// It is a refusal, not a condition: every caller of validatePrincipal is on an
// authentication path, and a path that cannot validate a principal must not
// authenticate one.
var errPrincipalValidatorAbsent = errors.New("no principal validator is configured")

// validatePrincipal reloads the principal and refuses a suspended or deleted
// one. It FAILS CLOSED when no validator is composed.
//
// It used to return `(user, nil)` in that case, and that was safe only by
// accident: the forwarded path guarded nil separately a few lines before
// calling this, so the open default was unreachable *there*. The other three
// paths — X-API-Key, the `elitea_session` cookie, and Bearer — had no such
// guard and went straight through.
//
// The session path is the one that mattered. verifySessionCookie is an HMAC
// check with no database read, so on a deployment with a session secret and no
// validator, an unexpired cookie authenticated a user this service never
// looked up — including one since suspended or deleted. The token paths are
// less exposed because validateToken reads the store first, but "less exposed"
// is not a property worth relying on when the fix is one branch.
//
// One place decides for all four paths now, which is why the forwarded path's
// own pre-check is gone: two spellings of the same rule is how the rule ends
// up applied in one of them.
func validatePrincipal(ctx context.Context, cfg AuthConfig, user auth.User) (auth.User, error) {
	if cfg.PrincipalValidator == nil {
		return auth.User{}, errPrincipalValidatorAbsent
	}
	return cfg.PrincipalValidator.ValidatePrincipal(ctx, user)
}

// bearerCredentialKind is the credential kind of a principal a token
// validator returned for a bearer or an X-API-Key credential. Only the kinds
// a token validator produces pass: `token` and `system` (the personal access
// token validator) and `native` (the native validator, which alone sets
// NativeClientID). Any other kind, and none, is the zero kind, which resolves
// no administration set. A run token never reaches here: serveRunToken takes
// it first.
func bearerCredentialKind(user auth.User) auth.CredentialKind {
	if user.NativeClientID != "" {
		return auth.CredentialKindNative
	}
	switch user.CredentialKind {
	case auth.CredentialKindToken, auth.CredentialKindSystem:
		return user.CredentialKind
	}
	return auth.CredentialKindNone
}

func serveAuthenticated(next http.Handler, w http.ResponseWriter, r *http.Request, user auth.User, source auth.AuthenticationSource) {
	ctx := auth.ContextWithAuthenticatedUser(r.Context(), user, source)
	// A signed-in caller's traceparent now parents the handler's span
	// (ADR-0058 E8.1; the rule is at OtelMiddlewareWithTrust).
	ctx = continueClientTrace(ctx)
	ctx, next = withScheduledGates(ctx, next)
	next.ServeHTTP(w, r.WithContext(ctx))
}

func writeInactivePrincipal(w http.ResponseWriter) {
	writeJSONError(w, http.StatusUnauthorized, "authentication_error", "unauthenticated", "authenticated principal is inactive")
}

// The credential source each refusal names. One 401 burst looks the same from
// the outside on all four paths, so the log has to say which one refused.
const (
	sourceFormSession = "form_session_cookie"
	sourceAPIKey      = "api_key"
	sourceSession     = "session_cookie"
	sourceSealed      = "sealed_session_cookie"
	sourceToken       = "bearer_token"
)

// The reason a CREDENTIAL refusal names — the vocabulary of the 401 that is
// written before any principal is read.
//
// It exists because the "missing authorization header" body is written on
// four different findings and says the same thing about all of them (#537,
// #538). A browser holding a valid session got that body on one route in one
// run of three, and after the fact nobody could say whether the browser sent
// no cookie, sent one this deployment could not verify, or sent one that had
// expired: the branch wrote no log line at all. These reasons separate them.
const (
	// reasonNoCredential — no Authorization header, no X-API-Key, no Form
	// session cookie and no `elitea_session` cookie on the request.
	// `cookie_count` on the same line says whether the browser sent ANY
	// cookie, which is what tells "this client is not signed in" apart from
	// "this client's cookie jar lost exactly ours".
	reasonNoCredential = "no_credential"
	// reasonSessionSecretAbsent — the cookie arrived and this AuthConfig
	// carries no SessionSecret, so the cookie branch could not run. A
	// composition defect, and the class PR #819 removed by collapsing the
	// per-route literals into one apiGroupAuthConfig.
	reasonSessionSecretAbsent = "session_secret_not_configured"
	// The four ways verifySessionCookie refuses a cookie it did receive.
	reasonSessionMalformed    = "session_cookie_malformed"
	reasonSessionBadSignature = "session_cookie_signature_mismatch"
	reasonSessionExpired      = "session_cookie_expired"
	reasonSessionSubject      = "session_cookie_subject_invalid"
	// The refusals a SERVER-SIDE session names. They are separate from the
	// four above because they are answers about a ROW, not about a signature:
	// an operator reading "session_revoked" knows somebody signed out, and
	// reading "session_idle" knows a browser was left alone too long.
	reasonServerSessionUnknown = "session_unknown"
	reasonServerSessionRevoked = "session_revoked"
	reasonServerSessionExpired = "session_expired"
	reasonServerSessionIdle    = "session_idle"
	// reasonServerSessionUnreadable — the store did not answer. It is the one
	// reason in this list that is NOT a statement about the caller.
	reasonServerSessionUnreadable = "session_store_unavailable"
	// reasonLegacySessionRejected — the cookie is the pre-0117 signed form,
	// which a deployment with a session store refuses by default.
	reasonLegacySessionRejected = "legacy_session_cookie_rejected"
	// reasonAuthorizationHeaderMalformed — a Basic header that is not base64.
	reasonAuthorizationHeaderMalformed = "authorization_header_malformed"
	// reasonAuthorizationSchemeUnsupported — an Authorization header that is
	// neither Bearer nor Basic.
	reasonAuthorizationSchemeUnsupported = "authorization_scheme_unsupported"
	// reasonTokenRejected — the validator refused the bearer token or the
	// API key: an unknown, expired, revoked or badly signed credential.
	reasonTokenRejected = "token_rejected"
	// reasonTokenValidatorAbsent — this AuthConfig carries no Validator, so
	// no bearer token or API key can be read at all. A composition defect,
	// and the class behind #289 and regression findings F2 and C2. The LOG
	// names it; the caller gets the token_rejected answer, because the fact
	// is about the server and not about the credential.
	reasonTokenValidatorAbsent = "token_validator_not_configured"
	// reasonTokenStoreUnavailable — the validator could not ANSWER: the
	// token repository or its signing key is unavailable. Nothing about the
	// credential was read, so it is a 503 and not a 401 (see
	// writeTokenRefusal).
	reasonTokenStoreUnavailable = "token_store_unavailable"
	// reasonLegacyPATFormat — a valid personal access token in the legacy
	// signed format, on a deployment that refuses that format
	// (ELITEA_PAT_LEGACY_FORMAT=reject, issue 2961). 401.
	reasonLegacyPATFormat = "legacy_pat_format"
	// reasonMCPTokenNotAccepted — an access token of an MCP client on a
	// route that is not the endpoint it was issued for (ADR-0064). 403.
	reasonMCPTokenNotAccepted = "mcp_token_not_accepted"
	// reasonDeviceRevoked — a native access token whose device session was
	// revoked, expired or deactivated (ADR-0025). 401 device_revoked.
	reasonDeviceRevoked = "device_revoked"
	// reasonFormSessionRejected — the Form session cookie names no live
	// session of an active user: malformed, unknown, expired, signed out, or
	// a Form session while Form sign-in is off.
	reasonFormSessionRejected = "form_session_rejected"
)

// DeviceRevokedBody is the ADR-0025 `device_revoked` answer (coordinator
// decision 8). It is deliberately FLAT — `{"error":"device_revoked"}` — unlike
// the nested envelope every other refusal here uses, so a native client tells
// "wipe local data" (`error` is the string device_revoked) from "refresh once"
// (`error` is an object) without parsing a code.
var DeviceRevokedBody = map[string]string{
	"error":             "device_revoked",
	"error_description": "This device's sign-in was revoked. Sign in again.",
}

// WriteDeviceRevoked answers 401 device_revoked with the RFC 6750 challenge.
// The native token endpoint and the gateway edges write the same answer.
func WriteDeviceRevoked(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", error_description="device_revoked"`)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(DeviceRevokedBody)
}

// logCredentialRefusal writes the one line the credential branches had none
// of, and it is the whole of this change: no status, body or branch moves.
//
// It carries no principal identity and no credential material — not the
// cookie value, not the token, not the cookie NAMES. The caller is
// unauthenticated, so anything it supplied is attacker-controlled text in the
// operator's log. `cookie_count` is a count, which is the one fact about the
// request's cookies that is safe to keep and is also the discriminator #538
// needs.
func logCredentialRefusal(r *http.Request, source, reason string) {
	logCredentialRefusalAs(r, source, reason, authnRefusal{})
}

// logCredentialRefusalAs is logCredentialRefusal for a refusal that knows
// more for its signal (authn_signals.go). The line is the same; the one
// signal of the refusal is handed to the request's sink here, beside it.
func logCredentialRefusalAs(r *http.Request, source, reason string, refusal authnRefusal) {
	defer signalAuthnRefusal(r, source, reason, refusal)
	slog.WarnContext(r.Context(), "authentication refused the request",
		"source", source,
		"reason", reason,
		"method", r.Method,
		"path", r.URL.Path,
		"cookie_count", len(r.Cookies()),
		"has_cookie_header", r.Header.Get("Cookie") != "",
	)
}

// credentialRefusalAnswer maps one internal reason onto the 401 the CALLER
// reads: a code it can branch on, and a message a person can read.
//
// THE 401 USED TO SAY THE SAME THING ABOUT FOUR DIFFERENT FINDINGS.
// `{"code":"unauthenticated","message":"missing authorization header"}` was
// written when the browser sent nothing, when it sent a cookie signed by
// another deployment, when the cookie had expired, and when a server-side
// session had been revoked. #538 is what that cost: a journey holding a valid
// session was refused once in three runs, and the response was the only
// evidence that survived the run. The log line of #537 named the branch for an
// OPERATOR. This names it for the CLIENT, which is what a test harness, a
// browser console and an SDK actually see.
//
// THE STATUS DOES NOT MOVE. Every answer here is 401 `authentication_error`,
// and no branch of Auth changes. Only the code and the message become
// specific.
//
// WHAT IS NOT DISCLOSED. `session_secret_not_configured` is a statement about
// the SERVER, not about the caller's credential: it says this deployment
// cannot verify cookies at all. That is an operator's fact, so it stays in the
// log and the caller gets the generic answer. Every other reason here is a
// finding about the credential the caller itself supplied, which the caller
// already holds.
func credentialRefusalAnswer(source, reason string) (code, message string) {
	switch reason {
	case reasonNoCredential:
		// The message is unchanged, because for THIS reason it was always
		// true: no header and no cookie of ours arrived.
		return reasonNoCredential, "missing authorization header"
	case reasonSessionMalformed:
		return reasonSessionMalformed, "the session cookie is malformed"
	case reasonSessionBadSignature:
		return reasonSessionBadSignature, "the session cookie signature does not match"
	case reasonSessionExpired:
		return reasonSessionExpired, "the session cookie expired"
	case reasonSessionSubject:
		return reasonSessionSubject, "the session cookie names no usable subject"
	case reasonServerSessionUnknown:
		return reasonServerSessionUnknown, "the session is not known to this deployment"
	case reasonServerSessionRevoked:
		return reasonServerSessionRevoked, "the session was revoked"
	case reasonServerSessionExpired:
		return reasonServerSessionExpired, "the session expired"
	case reasonServerSessionIdle:
		return reasonServerSessionIdle, "the session was idle for too long"
	case reasonFormSessionRejected:
		return reasonFormSessionRejected, "the sign-in session is not valid"
	case reasonLegacySessionRejected:
		return reasonLegacySessionRejected, "the legacy session cookie is no longer accepted"
	case reasonAuthorizationHeaderMalformed:
		return reasonAuthorizationHeaderMalformed, "invalid basic auth encoding"
	case reasonAuthorizationSchemeUnsupported:
		return reasonAuthorizationSchemeUnsupported, "unsupported authorization scheme"
	case reasonLegacyPATFormat:
		return reasonLegacyPATFormat, "this personal access token uses the legacy format, which this deployment no longer accepts; create a new token"
	case reasonTokenRejected, reasonTokenValidatorAbsent:
		if source == sourceAPIKey {
			return reasonTokenRejected, "invalid api key"
		}
		return reasonTokenRejected, "token validation failed"
	default:
		// reasonSessionSecretAbsent and anything a later branch adds without
		// deciding what to disclose. The generic answer is the safe default.
		return "unauthenticated", "missing authorization header"
	}
}

// writeCredentialRefusal logs the refusal and answers it.
//
// One function, so a new refusal branch cannot log one reason and answer with
// another. That split is exactly how the four findings came to share one body.
func writeCredentialRefusal(w http.ResponseWriter, r *http.Request, source, reason string) {
	logCredentialRefusal(r, source, reason)
	code, message := credentialRefusalAnswer(source, reason)
	writeJSONError(w, http.StatusUnauthorized, "authentication_error", code, message)
}

// writeTokenRefusal answers a bearer token or API key that validateToken did
// not accept.
//
// THE STATUS FOLLOWS THE CAUSE, as it already does for a principal and for a
// server-side session. A validator that could not reach its store says so
// with auth.ErrCredentialValidationUnavailable, and that is a 503 with
// Retry-After: nothing about the credential was read. It used to be the same
// 401 `token_rejected` a revoked token gets, so a database hiccup told an SDK
// that its valid token was wrong, and a person reading the response could not
// tell a dependency fault from a bad credential (regression finding C2).
//
// A nil Validator stays a 401 for the caller. It is logged under its own
// reason so an operator can tell it apart from a genuinely refused token.
func writeTokenRefusal(w http.ResponseWriter, r *http.Request, source string, cfg AuthConfig, err error) {
	switch {
	case cfg.Validator == nil:
		writeCredentialRefusal(w, r, source, reasonTokenValidatorAbsent)
	case errors.Is(err, auth.ErrMCPTokenNotAccepted):
		// The native validator refuses a session with an audience before
		// it builds a principal, so refuseMCPToken never sees one.
		logCredentialRefusal(r, source, reasonMCPTokenNotAccepted)
		writeMCPTokenRefusal(w, r)
	case errors.Is(err, auth.ErrMCPResourceDisabled):
		// The token is its own resource's and live, and a global
		// administrator switched that resource off.
		logCredentialRefusal(r, source, reasonResourceDisabled)
		writeJSONError(w, http.StatusForbidden, errTypePermission, string(faults.NativeAuthResourceDisabled),
			faults.NativeAuthResourceDisabled.Sentence())
	case errors.Is(err, auth.ErrDeviceRevoked):
		// A NATIVE credential whose device session is gone (ADR-0025
		// decision 4). Only a validator that recognised a native token can
		// produce this error, so no existing caller sees the new body.
		logCredentialRefusal(r, source, reasonDeviceRevoked)
		WriteDeviceRevoked(w)
	case errors.Is(err, auth.ErrLegacyPATFormat):
		// A legacy-format personal access token under
		// ELITEA_PAT_LEGACY_FORMAT=reject (issue 2961). Its own reason, so
		// the owner learns to replace the token, not that it is wrong.
		writeCredentialRefusal(w, r, source, reasonLegacyPATFormat)
	case errors.Is(err, auth.ErrCredentialValidationUnavailable):
		logCredentialRefusal(r, source, reasonTokenStoreUnavailable)
		slog.ErrorContext(r.Context(), "the token store could not be read", "err", err)
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable,
			"server_error", reasonTokenStoreUnavailable, "token store unavailable")
	default:
		writeCredentialRefusal(w, r, source, reasonTokenRejected)
	}
}

// The reason each refusal names. The three are the whole vocabulary, and they
// exist to keep one distinction readable in the log: the principal store READ
// the principal and REFUSED it, or the store failed EARLY and read nothing.
const (
	// reasonPrincipalInactive — the store answered. The row is gone,
	// suspended, or does not match the claimed identity. 401.
	reasonPrincipalInactive = "principal_inactive"
	// reasonPrincipalUnavailable — the store did not answer. Nothing about
	// this principal was read. 503.
	reasonPrincipalUnavailable = "principal_store_unavailable"
	// reasonValidatorAbsent — this deployment composed no validator, so
	// nothing could read anything. 401, and a composition defect.
	reasonValidatorAbsent = "principal_validator_not_configured"
)

// writePrincipalRefusal answers a principal check that refused the request,
// and writes the one log line that says why (#537).
//
// THE STATUS FOLLOWS THE CAUSE. ErrPrincipalInactive is the store's answer
// about the principal, so it is a 401. Every other error is a dependency
// fault, so it is a 503. All five call sites used to write the same 401, which
// made a connection-pool timeout indistinguishable from a suspension: the
// answer was wrong, and three E2E runs of #519 read it as a session that
// expired mid-journey.
//
// THE DEFAULT IS 503, NOT 401. A validator reports a refusal with
// ErrPrincipalInactive, and authsvc.principalValidationError is the only
// producer of one. Anything else reaching this function is an error nobody
// classified, and an unclassified error is far more often a fault than a
// suspension. Defaulting the other way is what hid the fault in the first
// place.
//
// THE CAUSE NEVER CROSSES THE BOUNDARY. The bodies are fixed text. The error
// goes to the log only, because a pgx message names the host, the database and
// the query.
func writePrincipalRefusal(w http.ResponseWriter, r *http.Request, source string, claimed auth.User, err error) {
	// The account the valid credential named: the signal's actor.
	userID, _ := positiveSessionUserID(claimed.UserID)
	// A composition root that forgot the validator. It stays a 401 because the
	// request carries no proof this deployment would have accepted, and it is
	// logged apart from the two real answers: nothing was read, and nothing was
	// refused. This branch is what the forwarded path used to spell inline.
	if errors.Is(err, errPrincipalValidatorAbsent) {
		logPrincipalRefusal(r, source, reasonValidatorAbsent, userID, nil)
		writeInactivePrincipal(w)
		return
	}
	if err == nil || errors.Is(err, auth.ErrPrincipalInactive) {
		logPrincipalRefusal(r, source, reasonPrincipalInactive, userID, err)
		writeInactivePrincipal(w)
		return
	}
	logPrincipalRefusal(r, source, reasonPrincipalUnavailable, userID, err)
	writeJSONError(w, http.StatusServiceUnavailable, "api_error", "principal_store_unavailable",
		"the authenticated principal could not be validated")
}

// logPrincipalRefusal writes the line this path had none of.
//
// A `grep` of an elitea-main log for a 401 on this path returned nothing, so
// after the fact nobody could say whether a refusal was a suspension or an
// outage. One line per refused request closes that, and it names the source,
// the reason and the route.
//
// It carries no principal identity. The refused caller is not authenticated,
// so an id or an email in this line is attacker-controlled text in the
// operator's log.
func logPrincipalRefusal(r *http.Request, source, reason string, userID objectids.UserID, err error) {
	// The refusal's one signal, beside its line (authn_signals.go). The
	// request is not authenticated: pre-authentication, with the account.
	defer signalAuthnRefusal(r, source, reason, authnRefusal{userID: userID})
	attributes := []any{
		"source", source,
		"reason", reason,
		"method", r.Method,
		"path", r.URL.Path,
	}
	if err != nil {
		attributes = append(attributes, "error", err)
	}
	if reason == reasonPrincipalUnavailable {
		slog.ErrorContext(r.Context(), "principal validation could not read the principal store", attributes...)
		return
	}
	slog.WarnContext(r.Context(), "principal validation refused the request", attributes...)
}

// verifySessionCookie checks the HMAC session cookie and, when it refuses
// one, NAMES the check that refused it.
//
// The reason is returned rather than logged here so this function stays a
// pure check with no I/O, and so the caller decides whether a refusal is
// worth a line. It is "" on success. The four reasons are the four failing
// checks, in the order they run: the shape, the signature, the expiry and
// the subject. Splitting the shape and the signature apart matters for #538 —
// a truncated or re-encoded cookie fails the FIRST, and a cookie signed with
// another deployment's secret fails the SECOND, and those are different
// operator problems.
// verifySessionCookieWith checks token under secret, then under each of
// previous. A cookie refused for its signature under every key keeps that
// reason; any other refusal is the first key's that got past the MAC.
func verifySessionCookieWith(token, secret string, previous []string) (auth.User, string, bool) {
	user, reason, ok := verifySessionCookie(token, secret)
	for _, key := range previous {
		if ok || reason != reasonSessionBadSignature {
			break
		}
		user, reason, ok = verifySessionCookie(token, key)
	}
	return user, reason, ok
}

func verifySessionCookie(token, secret string) (auth.User, string, bool) {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return auth.User{}, reasonSessionMalformed, false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return auth.User{}, reasonSessionBadSignature, false
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return auth.User{}, reasonSessionMalformed, false
	}

	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return auth.User{}, reasonSessionMalformed, false
	}

	exp, ok := claims["exp"].(float64)
	if !ok || exp != float64(int64(exp)) {
		return auth.User{}, reasonSessionMalformed, false
	}
	if time.Now().Unix() > int64(exp) {
		return auth.User{}, reasonSessionExpired, false
	}

	var uid string
	switch v := claims["uid"].(type) {
	case string:
		uid = v
	case float64:
		uid = fmt.Sprintf("%d", int64(v))
	}
	if _, ok := positiveSessionUserID(uid); !ok {
		return auth.User{}, reasonSessionSubject, false
	}

	email, _ := claims["email"].(string)

	return auth.User{
		ID:       uid,
		UserID:   uid,
		Email:    email,
		AuthType: "session",
	}, "", true
}

// serverSessionRefusal names the refusal a browsersession error is, and says
// whether the store ANSWERED at all.
//
// The second return is the whole point. Four of these errors are answers about
// the session; anything else is a store that failed, and the two must not
// produce the same status. See the caller.
func serverSessionRefusal(err error) (string, bool) {
	switch {
	case errors.Is(err, browsersession.ErrNotFound),
		errors.Is(err, browsersession.ErrMalformedCookie):
		return reasonServerSessionUnknown, true
	case errors.Is(err, browsersession.ErrRevoked):
		return reasonServerSessionRevoked, true
	case errors.Is(err, browsersession.ErrExpired):
		return reasonServerSessionExpired, true
	case errors.Is(err, browsersession.ErrIdle):
		return reasonServerSessionIdle, true
	default:
		return reasonServerSessionUnreadable, false
	}
}

func positiveSessionUserID(value string) (objectids.UserID, bool) {
	return objectids.Param[objectids.UserID](value)
}

func validateToken(ctx context.Context, cfg AuthConfig, token string) (auth.User, error) {
	if cfg.Validator == nil {
		return auth.User{}, fmt.Errorf("authentication validator is not configured")
	}
	return cfg.Validator.ValidateToken(ctx, token)
}

// CredentialPlaneComposed reports whether this AuthConfig can identify a caller
// at all: a PrincipalValidator to check mutable account state, plus at least one
// source that reads a credential back.
//
// It is the constructor-side form of the question the composition root already
// asks (productionAuthenticationComposed in cmd/elitea-main). Route
// constructors used to demand a field only the Form authentication document
// composes (the forwarded-identity verifier, removed in #1359), so on an
// OIDC-only deployment — the E2E stack and every single-sign-on-only install —
// every such constructor refused a perfectly authenticated deployment, and the
// binary stopped with "invalid ... route dependencies" at boot.
//
// What must never be nil is the PrincipalValidator, because validatePrincipal
// returns the claimed user unchanged when it is absent (#301/#314/#370).
func (cfg AuthConfig) CredentialPlaneComposed() bool {
	if cfg.PrincipalValidator == nil {
		return false
	}
	return cfg.FormSessions != nil ||
		cfg.Validator != nil ||
		cfg.SessionSecret != ""
}
