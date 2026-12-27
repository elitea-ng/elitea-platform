package adminui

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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

type Config struct {
	StaticDir     string // path to admin_ui/static/dist
	ViteServerURL string // e.g. "/api/v2"
	BasePath      string // e.g. "/console"
	SecretKey     string // session cookie HMAC key
	// PreviousSecretKeys verify (never sign) a legacy session cookie signed
	// before the sso_session key rotated (internal/keys, issue 2972).
	PreviousSecretKeys []string

	// Resolver reads the operator's REAL administration-mode permissions.
	//
	// A nil Resolver means "no permissions". It never means "all permissions".
	// A mis-wired composition root must degrade closed.
	Resolver auth.PermissionResolver

	// FormSessions reads the Form plane's own browser session cookie
	// (`elitea_browser_auth`), the same reader apimw.Auth uses. Nil — every
	// deployment without an auth document — reads no Form cookie.
	FormSessions apimw.FormSessionAuthenticator

	// Sessions validates the SERVER-SIDE browser session an `elitea_session`
	// cookie names (shared migration 0117).
	//
	// It is required, not optional, on any deployment that has one. The cookie
	// no longer carries claims: after 0117 its value is an opaque identifier,
	// so the HMAC reader below finds nothing in it and this page would mark a
	// signed-in operator unauthenticated — the missing-identity defect this
	// file's comment records, reintroduced from the other side. A nil value keeps the
	// pre-0117 behaviour for a deployment that composes no store.
	Sessions BrowserSessions

	// RejectLegacySessionCookies refuses the pre-0117 signed cookie on this
	// page as apimw.Auth refuses it (browsersession.Policy, issue 2962):
	// TRUE unless ELITEA_SESSION_REJECT_LEGACY_COOKIES=false.
	RejectLegacySessionCookies bool

	// Emails resolves the operator's address for the nav footer. Optional:
	// without it the footer falls back to the generic word "Admin", which is
	// what it already did for every load served through the old
	// forwarded-identity path (the headers carried an ID, never an address).
	Emails EmailLookup
}

// BrowserSessions is the one read this page makes against the session store.
// *browsersession.Manager satisfies it.
type BrowserSessions interface {
	Validate(ctx context.Context, cookieValue string) (browsersession.Session, error)
}

// EmailLookup reads one user's address. *pgxpool.Pool does not satisfy it
// directly; the composition root adapts a pool, and a nil value is legal.
type EmailLookup interface {
	UserEmail(ctx context.Context, userID objectids.UserID) (string, error)
}

type Handler struct {
	cfg       Config
	indexOnce sync.Once
	indexHTML string
}

func NewHandler(cfg Config) *Handler {
	return &Handler{cfg: cfg}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	assetsDir := filepath.Join(h.cfg.StaticDir, "assets")
	r.Handle("/assets/*", http.StripPrefix(h.cfg.BasePath+"/assets/", http.FileServer(http.Dir(assetsDir))))
	// The default brand pack's typefaces (brand guide v3): the admin build
	// copies apps/elitea-web/public/brand/fonts to <StaticDir>/brand/fonts and
	// the console requests them at <BasePath>/brand/fonts/*.woff2.
	brandDir := filepath.Join(h.cfg.StaticDir, "brand")
	r.Handle("/brand/*", http.StripPrefix(h.cfg.BasePath+"/brand/", http.FileServer(http.Dir(brandDir))))
	r.Get("/*", h.ServeSPA)
	r.Get("/", h.ServeSPA)
	return r
}

type adminUIConfig struct {
	ViteServerURL string `json:"vite_server_url"`
	ViteBaseURI   string `json:"vite_base_uri"`
	UserID        any    `json:"user_id"`
	UserName      string `json:"user_name"`
	UserEmail     string `json:"user_email"`
	// Access is the one statement about the caller the console needs before
	// its first request: whether to mount at all. It tells apart a user who
	// holds no administration role, a caller with no (or an expired) session,
	// and a lookup that failed, which the SPA treats differently (refuse /
	// sign in / try again). Presentation only: every admin route re-checks.
	//
	// The flat permission list that used to ride beside it is gone (ADR-0059
	// decision 6, R4.9, issue 2623): what the console shows comes from the
	// capability document (GET /api/v2/console/capabilities), which the server
	// computes from the registry the gates use, and nothing else.
	Access string `json:"access"`
}

// The four values of adminUIConfig.Access.
const (
	// accessGranted: a resolved user holds at least one administration permission.
	accessGranted = "granted"
	// accessDenied: the user was resolved (or refused as suspended) and holds
	// no administration permission.
	accessDenied = "denied"
	// accessUnauthenticated: there is no usable session.
	accessUnauthenticated = "unauthenticated"
	// accessUnavailable: the answer could not be obtained (store or resolver
	// fault). It says nothing about the user.
	accessUnavailable = "unavailable"
)

// classifyResolverError maps a resolver refusal onto an Access value. Only
// the two "the store ANSWERED: no" errors are a denial; every other error is a
// fault, and a fault must never be shown to an operator as "you are not allowed"
// (see auth.ErrPrincipalUnavailable for the same rule on the 401/5xx split).
func classifyResolverError(err error) string {
	if errors.Is(err, auth.ErrPermissionDenied) || errors.Is(err, auth.ErrPrincipalInactive) {
		return accessDenied
	}
	return accessUnavailable
}

func accessFor(permissions []string) string {
	if len(permissions) > 0 {
		return accessGranted
	}
	return accessDenied
}

func (h *Handler) ServeSPA(w http.ResponseWriter, r *http.Request) {
	cfg := adminUIConfig{
		ViteServerURL: h.cfg.ViteServerURL,
		ViteBaseURI:   h.cfg.BasePath,
		// No identity found yet. Every branch below that finds one overwrites it.
		Access: accessUnauthenticated,
	}

	// Read the operator from the request, then resolve whether that operator
	// really holds any administration permission.
	//
	// TWO credential sources, in the order apimw.Auth reads them. Reading only
	// the second once lost the operator on a Form deployment:
	//
	//  1. The Form session. A Form deployment logs a browser in at
	//     /auth/login, which stores an opaque server-side session under
	//     `elitea_browser_auth` — a different cookie, with a different shape,
	//     from a different store. No `elitea_session` cookie exists on that
	//     browser at all, so source 2 found nothing and the page carried no
	//     identity: the console of that time showed an empty sidebar, and
	//     `user_name` was empty, so the footer read the generic fallback
	//     "Admin" rather than an address. Today the same miss would mark the
	//     operator `unauthenticated` and the console would not mount. This source used to be the X-Auth-*
	//     projection an authenticating edge copied onto the request; that edge
	//     plane is gone (#1359) and the cookie is read here instead.
	//
	//  2. The `elitea_session` HMAC cookie minted by internal/api/v2/auth's OIDC
	//     handler, for a deployment that authenticates through that path.
	//
	// Neither source is authorisation, and the order does not make one weaker:
	// both end at the same resolver, which reloads the user and refuses a
	// suspended one, and every admin route resolves the permissions again.
	//
	// DEFECT this replaces: the handler wrote a fixed list of 37 admin
	// permissions, plus roles ["super_admin"], for EVERY caller whose cookie
	// passed the HMAC and exp check. A rank-and-file user who opened
	// /console therefore saw the whole admin console. Every destructive
	// control stayed visible and enabled. Each click ended in a
	// server-side 403.
	// A suspended user with an unexpired cookie saw the same, because
	// verifySession never reads the database.
	//
	// The resolver closes both halves with one query: the administration mode
	// reads only roles with mode='administration', and the resolver refuses a
	// suspended user.
	//  0. The sealed break-glass session (ADR-0059 R2.7b). The console is the
	//     page the sealed sign-in lands on, and on the administration surface
	//     a live sealed session wins over the other cookies of the browser, as
	//     in apimw.Auth (auth_sealed.go). Its permissions are its elevation's
	//     only (CredentialKindSealed). A sealed cookie that is not a live
	//     sealed session counts as absent here too.
	if userID, access, ok := h.sealedSession(r); ok {
		cfg.Access = access
		if userID.Valid() {
			cfg.UserID = userID
			if email := h.lookupEmail(r.Context(), userID); email != "" {
				cfg.UserEmail = email
				cfg.UserName = email
			}
		}
	} else if principal, ok := h.formSessionPrincipal(r); ok {
		// The session carries an ID and never an address, so the display name
		// comes from the database — after the resolver has confirmed the user
		// is real and active, never before.
		userID, access := h.resolveFormSession(r.Context(), principal)
		cfg.Access = access
		if userID.Valid() {
			cfg.UserID = userID
			if email := h.lookupEmail(r.Context(), userID); email != "" {
				cfg.UserEmail = email
				cfg.UserName = email
			}
		}
	} else if cookie, err := r.Cookie("elitea_session"); err == nil {
		// SOURCE 2 IS NOW TWO SHAPES, and the prefix decides which. After
		// shared migration 0117 the cookie carries an opaque identifier and no
		// claims at all, so reading only the HMAC form would lose every
		// OIDC-authenticated operator — the same defect the comment above
		// records, from the other side.
		userID, ref, email, state := h.sessionIdentity(r, cookie.Value)
		cfg.Access = state
		if state == "" {
			cfg.Access = accessUnauthenticated
			if email != "" {
				cfg.UserEmail = email
				cfg.UserName = email
			}
			// The address and the id are set INDEPENDENTLY. A legacy cookie
			// can carry one and not the other — the shape
			// handler_injection_test.go drives — and dropping the address
			// because the id claim is missing would change what that test
			// guards for no reason.
			if userID.Valid() {
				cfg.UserID = userID
				cfg.Access = h.resolveAccess(r.Context(), userID, ref)
			}
		}
	}

	cfgJSON, _ := json.Marshal(cfg)

	indexHTML := h.loadIndex()

	// Replace asset paths from relative to absolute
	indexHTML = strings.ReplaceAll(indexHTML, `src="./assets`, fmt.Sprintf(`src="%s/assets`, h.cfg.BasePath))
	indexHTML = strings.ReplaceAll(indexHTML, `href="./assets`, fmt.Sprintf(`href="%s/assets`, h.cfg.BasePath))

	// Inject config.
	//
	// Emitted as a bare JS object literal, NOT as JSON.parse('...'). The quoted
	// form was a script-injection hole (CodeQL go/unsafe-quoting, critical): a
	// single quote anywhere in the payload closes the JS string literal early
	// and everything after it is executed as code. That is reachable, not
	// theoretical — cfg.UserEmail/UserName come from the session JWT's `email`
	// claim, and a single quote is legal in an email local part
	// (o'brien@example.com), so a user whose address contains one injects script
	// into the ADMIN page.
	//
	// Two properties make the bare form safe, and both matter:
	//   1. No surrounding quotes, so there is no string literal to break out of.
	//      JSON has been a syntactic subset of JavaScript since ES2019, so the
	//      value parses as an object literal directly.
	//   2. encoding/json escapes <, > and & to <, > and & by
	//      default, so a payload containing "</script>" cannot terminate the
	//      enclosing tag. Do NOT switch this to a json.Encoder with
	//      SetEscapeHTML(false) — that silently reopens the tag-breakout half.
	inlineConfigScript := fmt.Sprintf("window.admin_ui_config = %s;", string(cfgJSON))
	configScript := "<script>" + inlineConfigScript + "</script>"
	indexHTML = strings.Replace(indexHTML, "<!-- admin_ui_config -->", configScript, 1)

	// This page is per-operator and must never be replayed to another one.
	//
	// It carries the signed-in operator's address and whether they hold any
	// administration permission. Until the Form session
	// source above existed, the runtime deployment received a byte-identical
	// payload on every load — no access, empty name — so a cache could
	// not leak anything. It can now: with no directive and no validator, a
	// shared proxy or the browser's own disk cache may store this response and
	// serve it after a logout, or to the next person on the machine, who then
	// gets a fully populated admin console belonging to someone else.
	//
	// no-store rather than private/no-cache: there is nothing here worth
	// revalidating, and no-store is what every other identity-bearing response
	// in this service sets (internal/api/v2/auth/session.go's writeSessionJSON
	// and Logout, internal/api/middleware/internal_admin.go).
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	// The admin console runs with no Content-Security-Policy at all until this
	// line (issue #177). Only the browserauth login page set one.
	//
	// The threat is measured, not hypothetical: a critical script-injection
	// hole in THIS handler's own config injection (CodeQL go/unsafe-quoting)
	// was fixed a few lines above.
	//
	// nosniff goes with it: this body is assembled from a file on disk plus
	// injected JSON, and a browser that content-sniffs a mislabelled asset
	// undoes part of what the policy buys.
	w.Header().Set("Content-Security-Policy", spaContentSecurityPolicy(inlineConfigScript))
	w.Header().Set("Reporting-Endpoints", cspReportingEndpoints)
	w.Header().Set("X-Content-Type-Options", "nosniff")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, indexHTML)
}

// spaContentSecurityPolicy builds the policy for one rendered admin page.
//
// # What it does NOT do, stated first
//
// It does not defend the ONE inline script this handler emits against a
// payload injected into that script. The hash is computed over the bytes
// actually served, so an injected payload is inside the hashed block and the
// browser runs it. A nonce has the same property: the nonce sits on the tag
// that carries the payload. The `go/unsafe-quoting` hole above is closed by
// the JSON escaping, and it stays closed by its own test — not by this.
//
// # What it does do
//
//   - `script-src` carries no 'unsafe-inline'. Any OTHER inline script — a
//     separate <script> element reflected into the page, or one written into
//     an index.html on disk — has a different hash and does not run.
//   - `script-src 'self'` denies a foreign script origin, so a bootstrap
//     loader cannot pull the real payload from an attacker host.
//   - `connect-src 'self'` denies the exfiltration leg. Script running in
//     this page reaches the operator's address and session; with
//     no route off the origin, reading them is worth much less.
//   - `base-uri 'none'` stops an injected <base> from re-pointing every
//     relative asset and API path; `object-src 'none'` removes the plugin
//     surface; `frame-ancestors 'none'` blocks clickjacking of an
//     authenticated admin session; `form-action 'self'` keeps a POST here.
//
// The hash is derived from the response, never restated as a constant, so it
// cannot drift away from the script it authorises — which is the way a
// hash-based policy usually rots into a blank page.
//
// 'unsafe-inline' stays on style-src because Emotion (MUI's styling engine)
// injects <style> elements at runtime; that is a styling channel, not a script
// one. img-src allows data:/blob: because the brand pack's logos are data URIs
// (shared/brand/schema.ts: "data: URI or same-origin path"). Everything else
// falls back to default-src 'self': the bundle, the API and the fonts are all
// same-origin, and `ViteServerURL` is the hardcoded relative "/api/v2".
func spaContentSecurityPolicy(inlineScript string) string {
	digest := sha256.Sum256([]byte(inlineScript))
	return strings.Join([]string{
		"default-src 'self'",
		"base-uri 'none'",
		"object-src 'none'",
		"frame-ancestors 'none'",
		"form-action 'self'",
		"script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"font-src 'self' data:",
		"connect-src 'self'",
		cspReportDirectives,
	}, "; ")
}

// cspReportDirectives name where a browser sends a report of a blocked load
// (ADR-0058 E9.9b): `report-uri` for browsers that read only it, `report-to`
// for those that read the Reporting-Endpoints header. The path is relative,
// so it resolves to the origin this page is served from, where the route of
// E9.9a receives it. The web application's nginx policy
// (apps/elitea-web/nginx/security-headers.conf) and the sign-in pages
// (internal/api/browserauth) carry the same pair, and
// scripts/ci/check-csp-report-endpoint.mjs keeps the three in step.
const cspReportDirectives = "report-uri /api/v2/telemetry/csp; report-to csp"

// cspReportingEndpoints is the Reporting-Endpoints header the `report-to csp`
// directive names.
const cspReportingEndpoints = `csp="/api/v2/telemetry/csp"`

// resolveAccess answers whether one user holds any administration-mode
// permission: granted, denied, or unavailable when the resolver failed. It is
// a presentation hint for the admin SPA's boot gate and grants nothing: every
// admin route resolves the permissions again.
//
// The principal is the browser session the cookie named (kind `session`, with
// the server-side row's reference, 0 for the legacy signed cookie): since
// ADR-0059 R1.2a the credential decides the administration set, and a
// principal without a kind resolves none.
func (h *Handler) resolveAccess(ctx context.Context, userID objectids.UserID, sessionRef int64) string {
	if h.cfg.Resolver == nil {
		return accessUnavailable
	}
	resolution, err := h.cfg.Resolver.ResolvePermissions(
		ctx,
		auth.User{
			UserID:            userID.String(),
			CredentialKind:    auth.CredentialKindSession,
			BrowserSessionRef: sessionRef,
		},
		auth.PermissionModeAdministration,
		"",
	)
	if err != nil {
		slog.DebugContext(ctx, "admin ui: permission resolution refused or failed",
			"user_id", userID, "error", err)
		return classifyResolverError(err)
	}
	return accessFor(resolution.Permissions)
}

// sealedSession reads the sealed break-glass cookie. ok is false when the
// browser holds none, the store reads no sealed session, or the cookie is not
// a live sealed session: the other sources decide then. A store that did not
// answer is ok with the access "unavailable", never a fall-through to another
// session the person did not choose for the console.
func (h *Handler) sealedSession(r *http.Request) (objectids.UserID, string, bool) {
	cookie, err := r.Cookie(browsersession.SealedCookieName)
	if err != nil || cookie.Value == "" {
		return objectids.UserID{}, "", false
	}
	sealed, ok := h.cfg.Sessions.(apimw.SealedSessionValidator)
	if !ok || sealed == nil {
		return objectids.UserID{}, "", false
	}
	session, err := sealed.ValidateSealed(r.Context(), cookie.Value)
	if err != nil {
		if errors.Is(err, browsersession.ErrNotFound) || errors.Is(err, browsersession.ErrRevoked) ||
			errors.Is(err, browsersession.ErrExpired) || errors.Is(err, browsersession.ErrIdle) ||
			errors.Is(err, browsersession.ErrMalformedCookie) || errors.Is(err, browsersession.ErrSealedUnavailable) {
			return objectids.UserID{}, "", false
		}
		slog.WarnContext(r.Context(), "admin ui: sealed session store failed", "error", err)
		return objectids.UserID{}, accessUnavailable, true
	}
	principal := session.User()
	principal.BrowserSessionProvider = browsersession.ProviderSealed
	principal.CredentialKind = auth.CredentialKindSealed
	userID, access := h.resolveFormSession(r.Context(), principal)
	return userID, access, true
}

// formSessionPrincipal reads the Form session cookie. A missing, rejected or
// unreadable one yields no identity, and source 2 decides: this page renders
// for anybody and only ever withholds permissions, so a store outage must not
// become an error page.
func (h *Handler) formSessionPrincipal(r *http.Request) (auth.User, bool) {
	if h.cfg.FormSessions == nil {
		return auth.User{}, false
	}
	principal, err := h.cfg.FormSessions.AuthenticateFormSession(r)
	if err != nil {
		return auth.User{}, false
	}
	return principal, true
}

// resolveFormSession resolves the Form session's principal and whether it
// holds any administration-mode permission.
//
// It hands the WHOLE principal to the resolver rather than a bare numeric ID,
// so the resolver — the component that cross-checks the ids and reports the
// owning user — stays the one place that decides who this is.
//
// The returned user ID is 0 whenever the resolver refused or failed — an
// absent, suspended or unmatched principal — and the caller then injects no
// identity, not a partial one. The second value is the Access reason.
func (h *Handler) resolveFormSession(ctx context.Context, principal auth.User) (objectids.UserID, string) {
	if h.cfg.Resolver == nil {
		return objectids.UserID{}, accessUnavailable
	}
	resolution, err := h.cfg.Resolver.ResolvePermissions(
		ctx, principal, auth.PermissionModeAdministration, "",
	)
	if err != nil {
		// The principal's own strings stay out of the log: they identify a
		// user, and the line only has to say that this branch refused.
		slog.DebugContext(ctx, "admin ui: Form session permission resolution refused or failed",
			"error", err)
		return objectids.UserID{}, classifyResolverError(err)
	}
	if !resolution.UserID.Valid() {
		return objectids.UserID{}, accessDenied
	}
	return resolution.UserID, accessFor(resolution.Permissions)
}

// lookupEmail returns the operator's address, or "" when there is no lookup
// configured or the read fails. An empty result is not an error path for the
// page: the SPA falls back to the generic word "Admin" for the footer.
func (h *Handler) lookupEmail(ctx context.Context, userID objectids.UserID) string {
	if h.cfg.Emails == nil {
		return ""
	}
	email, err := h.cfg.Emails.UserEmail(ctx, userID)
	if err != nil {
		// Warn, not Debug. A lookup that was configured and then failed is a
		// mis-wiring or an outage, and the only symptom on screen is a footer
		// reading "Admin" — indistinguishable from a user who genuinely has no
		// address on file. At Debug the operator's report produces nothing in
		// the logs at any level production runs.
		slog.WarnContext(ctx, "admin ui: user email lookup failed", "user_id", userID, "error", err)
		return ""
	}
	return email
}

// sessionClaimUserID reads the `uid` claim of the session cookie: the GUID of
// the user, as text. It mirrors the reader in internal/api/v2/auth/session.go.
func sessionClaimUserID(claims map[string]any) (objectids.UserID, bool) {
	value, isText := claims["uid"].(string)
	if !isText {
		return objectids.UserID{}, false
	}
	return objectids.Param[objectids.UserID](value)
}

// sessionIdentity reads whichever of the two cookie formats arrived.
//
// The server-side form is tried FIRST, and only when this deployment composed
// a store; a value without the `s1.` prefix can only be the legacy signed
// cookie, and a value with it can only be an identifier. See
// browsersession.LooksServerSide for why the two cannot be confused.
//
// A refused session yields no identity and no reason. This page is the admin
// SPA's shell, not an API: it degrades to "unauthenticated", which mounts no
// console, and the operator is sent to the login start by the SPA's own
// session probe.
//
// The third value is "" when a session was read, and otherwise the Access
// reason: a session the store answered is gone (missing, revoked, expired,
// idle, malformed) is unauthenticated; a store fault is unavailable.
func (h *Handler) sessionIdentity(r *http.Request, value string) (objectids.UserID, int64, string, string) {
	if h.cfg.Sessions != nil && browsersession.LooksServerSide(value) {
		session, err := h.cfg.Sessions.Validate(r.Context(), value)
		if err != nil {
			if errors.Is(err, browsersession.ErrNotFound) || errors.Is(err, browsersession.ErrRevoked) ||
				errors.Is(err, browsersession.ErrExpired) || errors.Is(err, browsersession.ErrIdle) ||
				errors.Is(err, browsersession.ErrMalformedCookie) {
				return objectids.UserID{}, 0, "", accessUnauthenticated
			}
			slog.WarnContext(r.Context(), "admin ui: browser session store failed", "error", err)
			return objectids.UserID{}, 0, "", accessUnavailable
		}
		return session.UserID, session.Ref, session.Email, ""
	}
	if h.cfg.SecretKey == "" || h.cfg.RejectLegacySessionCookies {
		return objectids.UserID{}, 0, "", accessUnauthenticated
	}
	claims := h.verifySession(h.cfg.SecretKey, value)
	for _, previous := range h.cfg.PreviousSecretKeys {
		if claims != nil {
			break
		}
		claims = h.verifySession(previous, value)
	}
	if claims == nil {
		return objectids.UserID{}, 0, "", accessUnauthenticated
	}
	// The minting code writes the claim as `uid`. The old code read `user_id`,
	// so window.admin_ui_config.user_id was null on every page load. See
	// internal/api/v2/auth/session.go makeSessionToken. A cookie with no
	// usable `uid` still names an address, and the caller uses each half only
	// if it is there.
	userID, _ := sessionClaimUserID(claims)
	email, _ := claims["email"].(string)
	return userID, 0, email, ""
}

func (h *Handler) verifySession(secret, token string) map[string]any {
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return nil
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return nil
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil
	}

	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil
	}

	if exp, ok := claims["exp"].(float64); ok {
		if time.Now().Unix() > int64(exp) {
			return nil
		}
	}

	return claims
}

func (h *Handler) loadIndex() string {
	h.indexOnce.Do(func() {
		path := filepath.Join(h.cfg.StaticDir, "index.html")
		data, err := os.ReadFile(path)
		if err != nil {
			h.indexHTML = "<html><body>Admin UI not found</body></html>"
			return
		}
		h.indexHTML = string(data)
	})
	return h.indexHTML
}
