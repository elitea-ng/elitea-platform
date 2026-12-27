package auth

// The browser SAML 2.0 login: metadata, authentication request, and the
// assertion consumer service.
//
// # What this replaces
//
// `legacy/plugins/auth_saml` — a legacy runtime plugin that registers a
// provider with `auth_core` and spreads issuer, destination, NameID, ACS,
// signing, certificate and expiry behaviour through `routes/login.py`. There is
// no such plugin here, and until now no SAML at all: the type existed in
// `internal/auth/browserflow` as a provider string and nothing implemented it.
//
// The configuration is ONE typed provider revision
// (`elitea_auth.identity_providers`, shared migration 0095), authored on the
// admin Configuration page's Authentication section, and read here.
//
// # What is delegated, and what is emphatically not
//
// Verifying an XML digital signature is delegated to `gosaml2` — see
// saml_providers.go for why writing that here would be a bad idea. What is NOT
// delegated is the part of the contract that library leaves to its caller, and
// it is the part that matters most:
//
//	`RetrieveAssertionInfo` returns an EXPIRED assertion and one addressed to a
//	DIFFERENT AUDIENCE with `err == nil`. Both are reported on
//	`AssertionInfo.WarningInfo`, as `InvalidTime` and `NotInAudience`. A caller
//	that checks only the error accepts an assertion minted for another service
//	provider, and one minted last year.
//
// `assertionAcceptable` below is that check, and it is the reason this file
// does not simply hand `RetrieveAssertionInfo`'s output to the provisioning
// path.
//
// Three more checks are this file's own because the library performs none of
// them:
//
//   - **InResponseTo.** The library validates the response's `Destination`
//     against the ACS URL, and nothing about which login the response answers.
//     Without the check, an assertion captured from ANY login at this identity
//     provider can be posted to this endpoint. The identifier of the request
//     this browser started is held in a MAC-signed cookie and compared here.
//   - **Recipient.** `SubjectConfirmationData/@Recipient` names the endpoint
//     the assertion was minted for. The library checks the response-level
//     `Destination` only, and an identity provider that omits `Destination`
//     leaves nothing checked.
//   - **Clock skew.** The library has no tolerance: it flags `InvalidTime` the
//     moment `NotOnOrAfter` passes. The authored `clock_skew_seconds` is
//     applied by `conditionsAcceptable`, which re-reads the same two attributes
//     with the tolerance the operator authored.
//
// # The session this produces
//
// The same one the OIDC path produces: `resolveProvisionedUser` resolves the
// account from the provider subject, and `makeSessionToken` mints the
// `elitea_session` cookie. The subject is namespaced `saml:` so a NameID can
// never collide with an OIDC subject in the link table — the two are different
// identity spaces.
//
// The prefix alone does NOT stop an adoption, and reading it that way is what
// made this path unsafe on review. `joinAccountByEmail` also runs, and it
// decides by the email claim; its guard is what refuses an account another
// federated subject already holds. See FederatedRefPrefixes in oidc.go.

import (
	"context"
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	saml2 "github.com/russellhaering/gosaml2"
	"github.com/russellhaering/gosaml2/types"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

const (
	// The SAML routes (internal/api/auth_paths.go).
	SAMLMetadataPath = "/auth/saml/metadata"
	SAMLLoginPath    = "/auth/saml/login"
	SAMLACSPath      = "/auth/saml/acs"

	// samlRequestCookie holds the identifier of ONE authentication request,
	// with the redirect target, MAC-signed. See the InResponseTo note above:
	// this cookie is what binds an assertion to the login that asked for it.
	samlRequestCookie = "saml_request"

	// samlRequestLifetime bounds a login attempt. It is the same five minutes
	// the OIDC state and nonce cookies use.
	samlRequestLifetime = 300

	// maxSAMLResponseBytes bounds the posted form. A SAML response is a few
	// kilobytes; the bound is generous and exists so an unauthenticated POST
	// cannot ask this process to buffer an arbitrary body.
	maxSAMLResponseBytes = 1 << 20
)

// SAMLHandler serves the browser SAML login.
//
// Its CONFIGURATION is resolved per request rather than held here, so an
// operator authoring a provider on the admin page takes effect without a
// restart. See saml_providers.go.
type SAMLHandler struct {
	pool      *pgxpool.Pool
	secretKey string
	// previousSecrets verify (never sign) a request cookie signed before the
	// sso_session key rotated (WithPreviousSecrets).
	previousSecrets []string
	secureCookies   bool

	// firstLogin carries the same operator configuration the OIDC handler
	// holds, for the same reason: both planes provision, so both must apply it.
	firstLogin FirstLoginPolicy

	providers    IdentityProviderSource
	secretSource IdentitySecretSource

	// sessions and personalProjects are the two things router.go attaches
	// after construction. See OIDCHandler.WithSessionManager for why they are
	// setters.
	sessions         *browsersession.Manager
	personalProjects personalproject.AsyncEnsurer

	// personalProjectWait bounds how long a successful login waits for the
	// personal project it just asked for. Zero means defaultSignInProvisionWait;
	// only a test sets it, so the production path cannot be given a wait an
	// operator did not review. See signin.go's ensurePersonalProject.
	personalProjectWait time.Duration

	runtimeMu    sync.Mutex
	runtimeCache map[string]*samlRuntime

	// attempts is the begin/ACS limiter (signin_attempts.go). Nil unless
	// WithAttemptLimiter attached one.
	attempts *signInAttempts

	// retrieveAssertion and provision are the two steps of the ACS that need
	// a signed response and a database. Nil means the production steps
	// (runtime.provider.RetrieveAssertionInfo, provisionUser); only a test
	// sets them, to drive the ACS's own decisions around them.
	retrieveAssertion func(runtime *samlRuntime, encoded string) (*saml2.AssertionInfo, error)
	provision         func(ctx context.Context, runtime *samlRuntime, nameID, email, name string) (string, error)

	// fresh is the fresh sign-in primitive (saml_fresh.go). Nil: the fresh
	// route is not available. lookupFresh replaces the account lookup of the
	// fresh ACS; only a test sets it.
	fresh       *freshauth.Service
	lookupFresh freshLookup
}

// WithSessionManager gives this plane the server-side session store.
//
// SAML is the plane that needs it most: a LogoutRequest names the assertion's
// SessionIndex, and until the row existed there was nowhere to keep one. The
// row now carries it, which is what makes single logout buildable at all —
// router.go still mounts `/auth_saml/logout` as a local clear, and that is the
// remaining half of the work.
func (h *SAMLHandler) WithSessionManager(manager *browsersession.Manager) *SAMLHandler {
	if h == nil || manager == nil {
		return h
	}
	h.sessions = manager
	return h
}

// WithPersonalProjectEnsurer is the sign-in half of the personal-project fix.
func (h *SAMLHandler) WithPersonalProjectEnsurer(ensurer personalproject.AsyncEnsurer) *SAMLHandler {
	if h == nil || ensurer == nil {
		return h
	}
	h.personalProjects = ensurer
	return h
}

// WithPersonalProjectWait replaces the bound on the sign-in wait. See the OIDC
// plane's copy: it exists for the tests that measure the bound.
func (h *SAMLHandler) WithPersonalProjectWait(wait time.Duration) *SAMLHandler {
	if h == nil || wait <= 0 {
		return h
	}
	h.personalProjectWait = wait
	return h
}

// NewSAMLHandler builds the handler.
//
// There is no environment configuration to accept: SAML never had one, so a
// deployment federates SAML only through an authored provider.
func NewSAMLHandler(
	pool *pgxpool.Pool,
	secretKey string,
	providers IdentityProviderSource,
	secretSource IdentitySecretSource,
	secureCookies bool,
) *SAMLHandler {
	return &SAMLHandler{
		pool:          pool,
		secretKey:     secretKey,
		secureCookies: secureCookies,
		providers:     providers,
		secretSource:  secretSource,
		runtimeCache:  map[string]*samlRuntime{},
	}
}

// resolve answers the request itself when no provider is usable.
//
// The cause is logged and never returned: it names the identity provider, the
// vault entry or the database, and these responses go to an unauthenticated
// browser.
func (h *SAMLHandler) resolve(w http.ResponseWriter, r *http.Request) (*samlRuntime, bool) {
	runtime, err := h.runtime(r.Context())
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return nil, false
	}
	return runtime, true
}

// Metadata answers `GET /auth/saml/metadata`.
//
// It is the document an operator uploads at the identity provider, and it is
// SERVED rather than pasted together by hand there: entity ID, ACS URL, NameID
// format and the signing certificate all come from the same authored row the
// login path reads, so the two cannot drift.
//
// It is served for a provider with request signing OFF too. See
// serviceProviderMetadata for why that path does not call the library.
func (h *SAMLHandler) Metadata(w http.ResponseWriter, r *http.Request) {
	runtime, ok := h.resolve(w, r)
	if !ok {
		return
	}
	descriptor, err := serviceProviderMetadata(runtime)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	document, err := xml.MarshalIndent(descriptor, "", "  ")
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(document)
}

// samlMetadataValidity is how long a served descriptor says it stays valid. It
// is the seven days gosaml2's own Metadata uses, so both paths agree.
const samlMetadataValidity = 7 * 24 * time.Hour

// serviceProviderMetadata builds this deployment's SP descriptor.
//
// With a service-provider key attached (request signing on), it is the
// library's own descriptor, which carries that key's certificate. Without one,
// `SAMLServiceProvider.Metadata` cannot be called: it ALWAYS reads an
// encryption certificate and fails "empty SP encryption certificate" when there
// is none, so an unsigned provider had no metadata at all. That path builds the
// same `types.EntityDescriptor` here, with no KeyDescriptor: there is no key to
// publish, and assertions are still required to be signed.
//
// Neither library path writes a NameIDFormat, so the authored one is added to
// both.
func serviceProviderMetadata(runtime *samlRuntime) (*types.EntityDescriptor, error) {
	provider := runtime.provider
	var descriptor *types.EntityDescriptor
	if provider.SPKeyStore != nil || provider.SignAuthnRequests {
		// A provider that signs but has no key is a broken runtime; the library
		// refuses it, and that refusal is the right answer here.
		built, err := provider.Metadata()
		if err != nil {
			return nil, err
		}
		descriptor = built
	} else {
		descriptor = &types.EntityDescriptor{
			ValidUntil: provider.Clock.Now().UTC().Add(samlMetadataValidity),
			EntityID:   provider.ServiceProviderIssuer,
			SPSSODescriptor: &types.SPSSODescriptor{
				AuthnRequestsSigned:        false,
				WantAssertionsSigned:       !provider.SkipSignatureValidation,
				ProtocolSupportEnumeration: saml2.SAMLProtocolNamespace,
				AssertionConsumerServices: []types.IndexedEndpoint{{
					Binding:  saml2.BindingHttpPost,
					Location: provider.AssertionConsumerServiceURL,
					Index:    1,
				}},
			},
		}
	}
	if format := runtime.document.NameIDFormat; format != "" && descriptor.SPSSODescriptor != nil {
		descriptor.SPSSODescriptor.NameIDFormats = []string{format}
	}
	return descriptor, nil
}

// Login answers `GET /auth/saml/login`.
func (h *SAMLHandler) Login(w http.ResponseWriter, r *http.Request) {
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptSAMLBegin) {
		return
	}
	runtime, ok := h.resolve(w, r)
	if !ok {
		return
	}

	// The request document is built first so its ID can be remembered BEFORE
	// the browser leaves. Building the URL and then trying to recover the ID
	// from it would mean parsing back what was just encoded.
	//
	// NO EMBEDDED SIGNATURE, and the pairing below is not interchangeable. This
	// is the HTTP-Redirect binding, where SAML 2.0 puts the signature in the
	// QUERY STRING (SigAlg and Signature, over the deflated request) rather than
	// inside the XML — section 3.4.4.1 of the bindings specification. The
	// library's `BuildAuthRequestDocument` embeds an XML signature and its
	// `BuildAuthURLFromDocument` builds a POST-binding URL that does NOT
	// query-sign, so that pair produces a redirect whose signature most identity
	// providers ignore or reject. `NoSig` + `BuildAuthURLRedirect` is the pair
	// that signs the redirect the way the specification says.
	document, err := runtime.provider.BuildAuthRequestDocumentNoSig()
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	requestID := document.Root().SelectAttrValue("ID", "")
	if requestID == "" || strings.ContainsAny(requestID, oidcStateLimitSeparator+"|") {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, nil))
		return
	}

	// A limited sign-in (ADR-0059 R1.10b, recent_authentication.go):
	// ForceAuthn asks the identity provider to authenticate the person again
	// rather than answer from a session of its own, and the ACS holds the
	// assertion's AuthnInstant to the limit.
	limit, limited, err := requestedAuthenticationLimit(r.URL.Query())
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		return
	}
	requestedTarget := r.URL.Query().Get("target_to")
	target := safeRedirectTarget(requestedTarget)
	if limited && requestedTarget != "" && target != requestedTarget {
		// As on the OIDC plane: a limited sign-in returns to one page, so a
		// target it cannot follow is the caller's error, said so.
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, nil))
		return
	}
	if limited {
		// On THIS request's document, never on the cached service provider
		// (gosaml2's SAMLServiceProvider.ForceAuthn), which every concurrent
		// login shares. The attribute is set before BuildAuthURLRedirect
		// deflates and signs the document, so a signed request covers it.
		document.Root().CreateAttr("ForceAuthn", "true")
	}

	// The limit is bound to the SIGNED cookie, never read again from the
	// ACS's form: an assertion cannot be made to count as a fresh
	// authentication by anything the browser or the identity provider sends.
	http.SetCookie(w, &http.Cookie{
		Name: samlRequestCookie,
		Value: signBrowserValue(h.secretKey,
			encodeBoundLoginHead(requestID, limit, limited, boundSessionRef(h.sessions, r, limited))+"|"+target),
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: h.requestCookieSameSite(),
		MaxAge:   samlRequestLifetime,
	})

	// RelayState carries no meaning here. The redirect target is in the signed
	// cookie instead, because RelayState is echoed by the identity provider and
	// is therefore attacker-influenced — a target read from it would be an open
	// redirect through the login.
	authURL, err := runtime.provider.BuildAuthURLRedirect("", document)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	// The sign-in page passes the address a person typed. Microsoft Entra ID
	// reads a `login_hint` query parameter on its SAML endpoint and pre-fills
	// its sign-in form. The parameter is APPENDED, not merged through
	// url.Values: re-encoding would reorder the query, and a signed redirect
	// is verified over the exact SAMLRequest, RelayState and SigAlg bytes.
	// Only the query changes: the host is the identity provider's.
	// An identity provider that does not know the parameter ignores it.
	signInURL, err := url.Parse(authURL)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusServiceUnavailable, faults.New(faults.AuthSsoUnavailable, err))
		return
	}
	if hint := loginHint(r.URL.Query().Get("login_hint")); hint != "" {
		signInURL.RawQuery += "&login_hint=" + url.QueryEscape(hint)
	}
	http.Redirect(w, r, signInURL.String(), http.StatusFound)
}

// ACS answers `POST /auth/saml/acs`.
func (h *SAMLHandler) ACS(w http.ResponseWriter, r *http.Request) {
	// Admitted before the body is read or the assertion is validated.
	if !h.attempts.admit(w, r, browserapp.BrowserAttemptSAMLACS) {
		return
	}
	runtime, ok := h.resolve(w, r)
	if !ok {
		return
	}

	// A fresh sign-in (saml_fresh.go) is told by its own request cookie and the
	// RelayState of its request.
	if flowID, fresh := h.freshAnswer(w, r); fresh {
		h.freshACS(w, r, runtime, flowID)
		return
	}

	login, ok := h.readRequestCookie(r)
	requestID, target := login.requestID, login.targetTo
	if !ok {
		h.clearRequestCookie(w)
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuthSamlMissingCookie, nil))
		samlSignInFailed(r, browserapp.SignInStateInvalid)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxSAMLResponseBytes)
	if err := r.ParseForm(); err != nil {
		h.clearRequestCookie(w)
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		samlSignInFailed(r, browserapp.SignInRequestInvalid)
		return
	}
	encoded := r.PostFormValue("SAMLResponse")
	if encoded == "" {
		h.clearRequestCookie(w)
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.AuthSamlMissingResponse, nil))
		samlSignInFailed(r, browserapp.SignInRequestInvalid)
		return
	}
	// A limited sign-in that bound a session, posted cross-site without the
	// session cookie: post it again from this origin first (saml_hop.go).
	// Nothing is verified or consumed here; the request cookie stays for
	// the second POST.
	if needsSameSiteHop(login, r) {
		writeSameSiteHop(w, r)
		return
	}
	// From here the login is single use: the request cookie is cleared
	// before the assertion is examined.
	h.clearRequestCookie(w)

	assertion, err := h.retrieveAssertionInfo(runtime, encoded)
	if err != nil {
		// The library's error names the element or the signature that failed.
		// It is logged and not returned: the browser gets one sentence.
		slog.Error("SAML: the assertion was refused", "err", err, "provider", runtime.origin)
		http.Error(w, "assertion verification failed", http.StatusUnauthorized)
		samlSignInFailed(r, browserapp.SignInAssertionInvalid)
		return
	}
	if reason, acceptable := assertionAcceptable(assertion, runtime, requestID); !acceptable {
		slog.Error("SAML: the assertion is verified but not acceptable",
			"reason", reason, "provider", runtime.origin)
		http.Error(w, "assertion verification failed", http.StatusUnauthorized)
		samlSignInFailed(r, browserapp.SignInAssertionInvalid)
		return
	}

	// A limited sign-in must prove a recent authentication. Refused BEFORE
	// any account is touched or session written, as the OIDC callback
	// refuses a stale auth_time. See checkAuthnInstant.
	skew := time.Duration(max(runtime.clockSkewSeconds, 0)) * time.Second
	authenticatedAt, proven, recent := checkAuthnInstant(assertion.AuthnInstant, login, skew, time.Now())
	if !recent {
		slog.Warn("SAML: refused a ForceAuthn sign-in without a recent authentication",
			"provider", runtime.origin, "authn_instant_present", assertion.AuthnInstant != nil,
			"max_age_seconds", int64(login.limit/time.Second))
		http.Redirect(w, r, SignInErrorURL(target), http.StatusFound)
		samlSignInFailed(r, browserapp.SignInAuthenticationNotRecent)
		return
	}

	email, name := samlIdentity(assertion, runtime.document)
	email = normalizeAssertedEmail(email)
	if email == "" {
		slog.Error("SAML: the assertion carries no email address", "provider", runtime.origin)
		http.Error(w, "email attribute required", http.StatusBadRequest)
		samlSignInFailed(r, browserapp.SignInEmailMissing)
		return
	}

	userID, err := h.provisionFor(r.Context(), runtime, assertion.NameID, email, name)
	if err != nil {
		h.writeProvisioningFailureWithRequest(w, r, err, email)
		return
	}

	numericUserID, ok := sessionUserID(userID)
	if !ok {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.New(faults.AuthUserProvisioningFailed, nil, slog.String("provider", "saml")))
		return
	}
	if issued, _ := issueOrStepUpBrowserSession(w, h.sessions, h.secretKey, h.secureCookies, login.sessionRef, browsersession.NewSession{
		UserID:   numericUserID,
		Email:    email,
		Provider: browsersession.ProviderSAML,
		// The configured provider row the sign-in went through, named on
		// the session's audit rows (ADR-0058 E10.3).
		IdentityProvider: sessionIdentityProvider(runtime.binding),
		// The value a LogoutRequest must name. Empty when the identity
		// provider sent no SessionIndex, which is legal and only means single
		// logout cannot address this session.
		ProviderSessionIndex: assertion.SessionIndex,
		// The AuthnInstant of a ForceAuthn sign-in, proven. Any other
		// sign-in records no time (see checkAuthnInstant), so it never
		// counts as a recent authentication.
		AuthenticatedAt:           authenticatedAt,
		AuthenticationTimeUnknown: !proven,
		AuthenticationProven:      proven,
		// The statement before any skew reading: a step-up compares it.
		StatedAuthenticatedAt: statedAuthnInstant(assertion.AuthnInstant, proven),
	}, r); !issued {
		return
	}
	ensurePersonalProject(h.personalProjects, userID, h.personalProjectWait)
	slog.Info("SAML login successful", "email", email, "user_id", userID, "provider", runtime.origin)
	http.Redirect(w, r, target, http.StatusFound)
}

// requestCookieSameSite picks the SameSite attribute of the request cookie.
//
// Identity providers return the assertion with the HTTP-POST binding: a
// cross-site, top-level POST to the ACS. Browsers send neither Strict nor Lax
// cookies on that request, so the binding cookie must be SameSite=None, which
// browsers accept only together with Secure. The cookie is HttpOnly, signed and
// single use, so None adds no exposure the binding does not already have.
//
// Without secureCookies (plain-http development) None would be rejected
// outright, so Lax is kept: the cookie is stored, but the browser will not
// return it on the cross-site POST. SAML POST binding therefore needs https.
// The clearing write must carry the same attributes as the original or the
// browser keeps the old cookie.
func (h *SAMLHandler) requestCookieSameSite() http.SameSite {
	if h.secureCookies {
		return http.SameSiteNoneMode
	}
	return http.SameSiteLaxMode
}

// clearRequestCookie clears the request cookie.
//
// The ACS clears it on every answer but the same-site hop, and before the
// assertion is examined, which is what makes a login attempt single use: a
// second POST of the same assertion arrives with no cookie and is refused
// before any verification runs. The hop (saml_hop.go) verifies nothing, so
// keeping the cookie for its one second POST consumes the login once all
// the same.
func (h *SAMLHandler) clearRequestCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     samlRequestCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: h.requestCookieSameSite(),
		MaxAge:   -1,
	})
}

// readRequestCookie returns what the signed request cookie holds.
//
// The cookie's head is `<request id>[:<max_age seconds>]`: the limit of a
// ForceAuthn sign-in. A cookie with no limit (an ordinary sign-in, or one a
// previous release set) is an ordinary sign-in.
func (h *SAMLHandler) readRequestCookie(r *http.Request) (samlLoginRequest, bool) {
	cookie, err := r.Cookie(samlRequestCookie)
	if err != nil || cookie.Value == "" {
		return samlLoginRequest{}, false
	}
	value, signed := verifyBrowserValueWith(h.secretKey, h.previousSecrets, cookie.Value)
	if !signed {
		return samlLoginRequest{}, false
	}
	separator := strings.Index(value, "|")
	if separator < 0 {
		return samlLoginRequest{}, false
	}
	head := value[:separator]
	request := samlLoginRequest{targetTo: safeRedirectTarget(value[separator+1:])}
	request.requestID = head
	if limitAt := strings.Index(head, oidcStateLimitSeparator); limitAt >= 0 {
		request.requestID = head[:limitAt]
	}
	request.limit, request.limited = decodeLoginHead(head)
	if request.limited {
		request.sessionRef = decodeLoginSessionRef(head)
	}
	if request.requestID == "" {
		return samlLoginRequest{}, false
	}
	return request, true
}

// retrieveAssertionInfo is the library's verification, or a test's stand-in.
func (h *SAMLHandler) retrieveAssertionInfo(runtime *samlRuntime, encoded string) (*saml2.AssertionInfo, error) {
	if h.retrieveAssertion != nil {
		return h.retrieveAssertion(runtime, encoded)
	}
	return runtime.provider.RetrieveAssertionInfo(encoded)
}

// provisionFor is provisionUser, or a test's stand-in.
func (h *SAMLHandler) provisionFor(ctx context.Context, runtime *samlRuntime, nameID, email, name string) (string, error) {
	if h.provision != nil {
		return h.provision(ctx, runtime, nameID, email, name)
	}
	return h.provisionUser(ctx, runtime.binding, nameID, email, name, runtime.document.AdoptSCIMUsers)
}

// assertionAcceptable applies every check `RetrieveAssertionInfo` leaves to its
// caller. It returns the reason for the log, never for the browser.
//
// READ THE HEADER OF THIS FILE BEFORE CHANGING IT. Two of these are warnings
// the library returns alongside `err == nil`, and dropping either accepts an
// assertion minted for a different service provider, or one that expired.
func assertionAcceptable(
	assertion *saml2.AssertionInfo,
	runtime *samlRuntime,
	requestID string,
) (string, bool) {
	if assertion.WarningInfo == nil {
		// The library always sets it. A nil is a shape this code does not
		// understand, and "no warnings" is the wrong thing to assume about a
		// structure that carries the audience and expiry verdicts.
		return "the assertion carries no verification result", false
	}
	if assertion.WarningInfo.NotInAudience {
		return "the assertion names a different audience", false
	}
	if assertion.WarningInfo.InvalidTime && !conditionsAcceptable(assertion, runtime.clockSkewSeconds) {
		return "the assertion is outside its validity window", false
	}
	if assertion.NameID == "" {
		return "the assertion carries no NameID", false
	}

	confirmation := subjectConfirmationData(assertion)
	if confirmation == nil {
		return "the assertion carries no subject confirmation data", false
	}
	// The assertion must answer THIS login. See the header.
	if confirmation.InResponseTo != requestID {
		return "the assertion answers a different authentication request", false
	}
	// And it must have been minted for THIS endpoint. The library checks the
	// response-level Destination, which an identity provider may omit.
	if confirmation.Recipient != "" && confirmation.Recipient != runtime.document.ACSURL {
		return "the assertion was minted for a different endpoint", false
	}
	return "", true
}

// conditionsAcceptable re-reads the assertion's time conditions with the
// authored tolerance.
//
// It runs ONLY when the library has already flagged the assertion as out of
// its window, so with a zero skew the two agree and this returns false. The
// tolerance is bounded at authoring time (identityproviders.MaxClockSkewSeconds),
// so it cannot be widened into an extension of the assertion's lifetime.
func conditionsAcceptable(assertion *saml2.AssertionInfo, skewSeconds int) bool {
	if skewSeconds <= 0 || len(assertion.Assertions) == 0 {
		return false
	}
	conditions := assertion.Assertions[0].Conditions
	if conditions == nil {
		return false
	}
	skew := time.Duration(skewSeconds) * time.Second
	now := time.Now()

	notBefore, err := time.Parse(time.RFC3339, conditions.NotBefore)
	if err != nil {
		return false
	}
	notOnOrAfter, err := time.Parse(time.RFC3339, conditions.NotOnOrAfter)
	if err != nil {
		return false
	}
	return !now.Before(notBefore.Add(-skew)) && !now.After(notOnOrAfter.Add(skew))
}

// subjectConfirmationData reaches the element carrying InResponseTo and
// Recipient, without assuming any of its ancestors exist.
func subjectConfirmationData(assertion *saml2.AssertionInfo) *samlConfirmation {
	if len(assertion.Assertions) == 0 {
		return nil
	}
	subject := assertion.Assertions[0].Subject
	if subject == nil || subject.SubjectConfirmation == nil ||
		subject.SubjectConfirmation.SubjectConfirmationData == nil {
		return nil
	}
	data := subject.SubjectConfirmation.SubjectConfirmationData
	return &samlConfirmation{InResponseTo: data.InResponseTo, Recipient: data.Recipient}
}

// samlConfirmation is the two attributes this file checks, lifted out of the
// library's type so the checks above read as checks rather than as five levels
// of field access.
type samlConfirmation struct {
	InResponseTo string
	Recipient    string
}

// defaultSAMLEmailAttributes are the attribute names an identity provider
// commonly uses for the address, in the order they are tried.
//
// The authored `email_attribute` wins when it is set. This list exists so a
// provider that uses the ordinary names works without the operator having to
// discover which one it sends.
var defaultSAMLEmailAttributes = []string{
	"http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress",
	"urn:oid:0.9.2342.19200300.100.1.3",
	"email",
	"mail",
	"emailAddress",
}

var defaultSAMLNameAttributes = []string{
	"http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name",
	"urn:oid:2.16.840.1.113730.3.1.241",
	"displayName",
	"name",
	"cn",
}

// samlIdentity resolves the address and display name from the assertion.
//
// The NameID is used as the address ONLY when it looks like one. A persistent
// or transient NameID is an opaque identifier, and treating one as an email
// address would create an account whose address is a random string — and, worse,
// would let it match nothing on a later login when the identifier rotates.
func samlIdentity(
	assertion *saml2.AssertionInfo,
	document identityproviders.SAMLDocument,
) (email, name string) {
	email = samlAttribute(assertion, document.EmailAttribute, defaultSAMLEmailAttributes)
	if email == "" && strings.Contains(assertion.NameID, "@") {
		email = assertion.NameID
	}
	name = samlAttribute(assertion, document.NameAttribute, defaultSAMLNameAttributes)
	return strings.TrimSpace(email), strings.TrimSpace(name)
}

func samlAttribute(assertion *saml2.AssertionInfo, authored string, fallbacks []string) string {
	names := fallbacks
	if authored != "" {
		// The authored name is used ALONE, not merged with the fallbacks. An
		// operator who names an attribute has told this service where to look,
		// and quietly reading a different one when theirs is absent would make
		// a misconfiguration look like a working login against the wrong field.
		names = []string{authored}
	}
	for _, candidate := range names {
		attribute, ok := assertion.Values[candidate]
		if !ok || len(attribute.Values) == 0 {
			continue
		}
		if value := strings.TrimSpace(attribute.Values[0].Value); value != "" {
			return value
		}
	}
	return ""
}

// provisionUser resolves the account this login belongs to.
//
// It is the OIDC path's resolution, with a `saml:` subject namespace. Sharing
// it is the point: the takeover and orphaning defects that
// `resolveProvisionedUser` documents are properties of the RESOLUTION ORDER,
// not of the protocol, and a second copy here would be a second place for them
// to come back.
//
// `requireVerifiedEmail` is FALSE, and that is not an oversight. SAML has no
// `email_verified` claim: an assertion's attributes are what the identity
// provider asserts, and there is no separate statement about the address to
// require. Passing true would refuse every SAML login.
//
// FOR THE SAME REASON THE VERIFIED ADDRESS PASSED BELOW IS "". An `email:`
// entry of `initial_global_admins` matches a STATED verification, and a SAML
// assertion states nothing about the address it carries. To treat the address
// as verified here would hand the administration role to whoever the identity
// provider says the person is, which is the takeover class this plane refuses
// by construction. A SAML deployment names its first administrator by
// `saml:<nameid>` — a value the operator can read off
// `GET /api/v2/social/author` after one sign-in, and one that is often the
// address already. If a future SAML document gains an explicit operator flag
// that marks its address attribute trusted, this is the ONE call site that
// reads it.
//
// `adoptSCIMUsers` is the provider's `adopt_scim_users`: whether this first
// login may adopt a SCIM-provisioned account. See joinAccountByEmail.
func (h *SAMLHandler) provisionUser(
	ctx context.Context, binding identityrepo.ProviderBinding, nameID, email, name string, adoptSCIMUsers bool,
) (string, error) {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	providerRef := SAMLProviderRefPrefix + nameID
	userID, err := resolveProvisionedUserFor(ctx, tx, binding, providerRef, email, name, nil, false, adoptSCIMUsers)
	if err != nil {
		return "", err
	}
	if err := applyFirstLoginGrants(ctx, tx, userID, providerRef, "", h.firstLogin); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return userID.String(), nil
}

// WithFirstLoginPolicy applies the deployment's initial-administrator list to
// this handler. See first_login.go.
func (h *SAMLHandler) WithFirstLoginPolicy(policy FirstLoginPolicy) *SAMLHandler {
	if h == nil {
		return h
	}
	h.firstLogin = FirstLoginPolicy{
		InitialGlobalAdmins: append([]string(nil), policy.InitialGlobalAdmins...),
	}
	return h
}

// writeProvisioningFailure maps the resolution's outcomes to responses, in the
// same words the OIDC path uses.
func (h *SAMLHandler) writeProvisioningFailure(w http.ResponseWriter, err error, email string) {
	h.writeProvisioningFailureWithRequest(w, nil, err, email)
}

func (h *SAMLHandler) writeProvisioningFailureWithRequest(w http.ResponseWriter, r *http.Request, err error, email string) {
	switch {
	case errors.Is(err, errUserSuspended):
		slog.Warn("SAML: suspended user attempted login", "email", email)
		http.Error(w, "account suspended", http.StatusForbidden)
		samlSignInFailedAs(r, browserapp.SignInAccountSuspended, suspendedUserID(err))
	case errors.Is(err, errReservedAccount):
		slog.Warn("SAML: refused a login as the reserved break-glass account")
		http.Error(w, "this account cannot sign in through single sign-on", http.StatusForbidden)
		samlSignInFailed(r, browserapp.SignInReservedAccount)
	case identityConflictCauseOf(err) == conflictProviderNotBound:
		// The NameID is linked, but not to this provider and IdP entity id
		// (issue 2558): usually an edit of the provider's entity id.
		slog.Warn("SAML: refused a login whose link is bound to another provider or issuer", "email", email)
		http.Error(w, providerNotBoundMessage, http.StatusConflict)
		samlSignInFailed(r, browserapp.SignInIdentityConflict)
	case errors.Is(err, errIdentityConflict):
		// The subject and the address name two different accounts. Only an
		// operator can decide which one survives, so the login stops here
		// rather than picking one.
		slog.Warn("SAML: refused a login that names two accounts", "email", email)
		http.Error(w, "this identity is already linked to another account", http.StatusConflict)
		samlSignInFailed(r, browserapp.SignInIdentityConflict)
	default:
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.New(faults.AuthUserProvisioningFailed, err, slog.String("provider", "saml")))
	}
}

// statedAuthnInstant is a proven AuthnInstant as the provider stated it, or
// zero.
func statedAuthnInstant(authnInstant *time.Time, proven bool) time.Time {
	if !proven || authnInstant == nil {
		return time.Time{}
	}
	return authnInstant.UTC()
}

// WithPreviousSecrets adds the keys that still verify (never sign) a request
// cookie: the sso_session purpose's earlier keys inside their overlap window
// (internal/keys, issue 2972).
func (h *SAMLHandler) WithPreviousSecrets(previous ...string) *SAMLHandler {
	h.previousSecrets = append([]string(nil), previous...)
	return h
}
