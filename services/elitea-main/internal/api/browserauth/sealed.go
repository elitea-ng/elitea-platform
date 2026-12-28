package browserauth

// The sealed break-glass sign-in page (ADR-0059 decision 5, "Path 2: a sealed
// credential when single sign-on is down"; story R2.7b, issue 2600).
//
// When the identity provider is down this page is the way in. It is a public
// route outside the authentication middleware, rendered by the server: one
// form, inline CSS admitted by its hash, and a CSP with no script source, so
// it renders with scripts blocked and loads no application bundle. It calls
// no identity provider, no mail server and no message bus: everything it
// reads and writes is PostgreSQL, through SealedStore.
//
// THE ORDER OF THE CHECKS of a submission is the safety property:
//
//  1. the source network range, when one is configured
//     (ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS), on the client address
//     resolved through the trusted proxy list;
//  2. the per-client attempt limit (BrowserAttemptSealedCredential): per
//     client only, no global row, so failures from one client cannot lock
//     the page for another;
//  3. the shape of the credential: a malformed value, or a split credential
//     with one half, is refused here and costs neither a lookup nor a hash;
//  4. the selector lookup: an unknown selector costs no hash;
//  5. ONE Argon2id comparison behind a concurrency limit; a full limit
//     answers 429 at once, it does not queue;
//  6. the credential's state, the reason of an unbound credential, and in
//     the sign-in transaction the bound person's state with the one-statement
//     consume.
//
// Every refusal answers the same page with the same status, whatever failed;
// the cause is logged server-side. A refusal at steps 3 to 6 (an attempt the
// limiter admitted) also writes one decision security audit event
// (adminaccess.SealedSignInRefusedAction) with the cause and a keyed digest
// of the client, never a text the caller supplied; a refusal at steps 1 and
// 2 writes none, so a flood cannot grow the audit chain beyond the limit.
// Those two raise a security signal instead (issue 3341): step 1
// access.authn_failed (plane sealed, reason source_not_allowed), step 2
// access.authn_throttled (stage sealed_credential), both to the
// pre-authentication budget, which folds a flood per client and second and
// caps the rows. The signal holds no form field and names no account; the
// answer is the same page either way.
//
// A success sets the sealed session's cookie (browsersession.SetSealedCookie:
// `__Host-`, so the page needs HTTPS) and sends the browser to the console.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"html/template"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// SealedSignInPath is the page's route, GET to render and POST to submit:
// adminaccess.SealedSignInRoute, the marker the sunset check reads, under
// BasePath (TestSealedSignInPathIsUnderBasePath).
const SealedSignInPath = adminaccess.SealedSignInRoute

// SealedLandingPath is where a successful sign-in sends the browser: the
// administration console, the only surface the sealed cookie is read on.
const SealedLandingPath = consoleaddr.UIBase + "/"

// DefaultSealedConcurrentChecks bounds the Argon2id comparisons (64 MiB each)
// one replica runs at once.
const DefaultSealedConcurrentChecks = 2

// sealedDefaultReason is the elevation's reason when a person signs in with
// a credential bound to them and gives none. An unbound credential has no
// default: its reason names the person.
const sealedDefaultReason = "Sealed sign-in by the person the credential is bound to"

const (
	// maxSealedFormBytes holds a 2000-character reason of 4-byte characters
	// once percent-encoded (24 000 bytes), and the credential fields.
	maxSealedFormBytes   = int64(32 << 10)
	maxSealedFieldBytes  = 256
	minClientDigestKey   = 32
	sealedClientDigestID = "elitea-sealed-signin-client-v1\x00"
)

// errSealedNotReady: an elevation may not start now (SealedConfig.Ready).
var errSealedNotReady = errors.New("the provisional grant interception is off")

// sealedCorrelationID is the request's trace id, as the other elevation
// routes record it; empty without a trace.
func sealedCorrelationID(ctx context.Context) string {
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		return spanContext.TraceID().String()
	}
	return ""
}

// ErrInvalidSealedConfiguration refuses an incomplete sealed page.
var ErrInvalidSealedConfiguration = errors.New("invalid sealed sign-in configuration")

//go:embed templates/sealed.html
var sealedTemplateSource string

//go:embed templates/sealed.css
var sealedStyleSource string

// SealedCSP is the page's policy: no script, no image, no font, no
// connection; the inline stylesheet by its hash; the form posts to itself.
// setAuthPagePolicy serves it with the report endpoint appended.
var SealedCSP = "default-src 'none'; script-src 'none'; style-src " + cspHashSource(sealedStyleSource) +
	"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// SealedSignIn is what a sign-in that passed every check asks the store for.
type SealedSignIn struct {
	Candidate     adminaccess.SealedCandidate
	Reason        string
	At            time.Time
	CorrelationID string
}

// SealedStore is everything the page reads and writes, all in PostgreSQL.
type SealedStore interface {
	// LookupSealed reads the row a selector names; an unknown selector is
	// the refusal adminaccess.SealedRefusalUnknown.
	LookupSealed(ctx context.Context, selector string) (adminaccess.SealedCandidate, error)
	// SignInSealed consumes the credential, starts the sealed session and
	// its elevation, and writes credential_used, started and the activation
	// notices, in one transaction. A refusal (the person is not active, the
	// credential was used meanwhile) is an adminaccess sealed refusal.
	SignInSealed(ctx context.Context, signIn SealedSignIn) (browsersession.SealedSession, error)
	// RecordRefusal writes the decision event of a refused sign-in.
	RecordRefusal(ctx context.Context, refusal adminaccess.SealedSignInRefusal) error
}

// SealedHasher is the one Argon2id comparison (adminaccess.SealedDigestMatches).
type SealedHasher interface {
	Matches(digest, verifier string) (bool, error)
}

// Argon2idHasher is the production SealedHasher.
type Argon2idHasher struct{}

// Matches compares in constant time.
func (Argon2idHasher) Matches(digest, verifier string) (bool, error) {
	return adminaccess.SealedDigestMatches(digest, verifier)
}

// SealedClientResolver resolves the client address through the trusted
// proxy list (TrustedProxyResolver.ResolveClientAddress).
type SealedClientResolver interface {
	ResolveClientAddress(*http.Request) (netip.Addr, error)
}

// SealedConfig is the page's configuration.
type SealedConfig struct {
	// SourceCIDRs is the optional source network range; empty admits every
	// address (ADR-0059 owner decision 4).
	SourceCIDRs []string
	// ClientDigestKey keys the client digest of the refusal events; at
	// least 32 bytes.
	ClientDigestKey []byte
	// MaxConcurrentChecks bounds the comparisons; 0 is the default.
	MaxConcurrentChecks int
	// Ready reports whether an elevation may start now: the provisional
	// grant switch of the elevation controls (api.ElevationStartControls.
	// ProvisionalGrants). false answers 503 before the credential is
	// consumed. Required.
	Ready  func() bool
	Clock  func() time.Time
	Logger *slog.Logger
}

// SealedHandler serves the page.
type SealedHandler struct {
	store     SealedStore
	hasher    SealedHasher
	attempts  AttemptAdmitter
	clients   SealedClientResolver
	ranges    []netip.Prefix
	digestKey []byte
	checks    chan struct{}
	ready     func() bool
	clock     func() time.Time
	logger    *slog.Logger
	page      *template.Template
}

// NewSealedHandler builds the page; every dependency is required.
func NewSealedHandler(store SealedStore, hasher SealedHasher, attempts AttemptAdmitter,
	clients SealedClientResolver, config SealedConfig,
) (*SealedHandler, error) {
	if store == nil || hasher == nil || attempts == nil || clients == nil || config.Ready == nil ||
		len(config.ClientDigestKey) < minClientDigestKey || config.MaxConcurrentChecks < 0 {
		return nil, ErrInvalidSealedConfiguration
	}
	ranges, err := ParseSealedSourceCIDRs(config.SourceCIDRs)
	if err != nil {
		return nil, err
	}
	page, err := template.New("sealed.html").Parse(sealedTemplateSource)
	if err != nil {
		return nil, ErrInvalidSealedConfiguration
	}
	checks := config.MaxConcurrentChecks
	if checks == 0 {
		checks = DefaultSealedConcurrentChecks
	}
	handler := &SealedHandler{
		store: store, hasher: hasher, attempts: attempts, clients: clients, ranges: ranges,
		digestKey: append([]byte(nil), config.ClientDigestKey...), checks: make(chan struct{}, checks),
		ready: config.Ready, clock: config.Clock, logger: config.Logger, page: page,
	}
	if handler.clock == nil {
		handler.clock = time.Now
	}
	if handler.logger == nil {
		handler.logger = slog.Default()
	}
	return handler, nil
}

// ParseSealedSourceCIDRs parses the optional source range; any entry that is
// not a CIDR is ErrInvalidSealedConfiguration.
func ParseSealedSourceCIDRs(cidrs []string) ([]netip.Prefix, error) {
	ranges := make([]netip.Prefix, 0, len(cidrs))
	for _, raw := range cidrs {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return nil, ErrInvalidSealedConfiguration
		}
		ranges = append(ranges, prefix.Masked())
	}
	return ranges, nil
}

// ServeHTTP routes the page's methods.
func (h *SealedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.render(w, http.StatusOK, sealedPageState{})
	case http.MethodHead:
		h.render(headResponseWriter{ResponseWriter: w}, http.StatusOK, sealedPageState{})
	case http.MethodPost:
		h.submit(w, r)
	case http.MethodOptions:
		h.headers(w)
		w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
		w.WriteHeader(http.StatusOK)
	default:
		h.headers(w)
		w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
		writeProblem(w, http.StatusMethodNotAllowed)
	}
}

type sealedPageState struct{ Error, Busy bool }

type sealedPage struct {
	Action      string
	Style       template.CSS
	Error, Busy bool
}

func (h *SealedHandler) headers(w http.ResponseWriter) {
	securityHeaders(w)
	setAuthPagePolicy(w.Header(), SealedCSP)
	// same-origin, not the Form page's no-referrer: under no-referrer a
	// browser sends `Origin: null` with the form's own POST, which the
	// cross-origin check would refuse. A same-origin policy still sends no
	// referrer to any other origin.
	w.Header().Set("Referrer-Policy", "same-origin")
}

func (h *SealedHandler) render(w http.ResponseWriter, status int, state sealedPageState) {
	h.headers(w)
	var body bytes.Buffer
	if err := h.page.Execute(&body, sealedPage{
		Action: SealedSignInPath,
		Style:  template.CSS(sealedStyleSource), //nolint:gosec // compiled into this binary
		Error:  state.Error, Busy: state.Busy,
	}); err != nil {
		writeProblem(w, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

// sealedSubmission is the parsed form.
type sealedSubmission struct {
	selector, verifier, reason string
}

// sealedAttempt carries what a refusal needs for its log line and its event.
type sealedAttempt struct {
	clientKey    string
	credentialID string
	candidate    adminaccess.SealedCandidate
}

func (h *SealedHandler) submit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	form, ok := h.readForm(w, r)
	if !ok {
		return
	}
	address, err := h.clients.ResolveClientAddress(r)
	if err != nil || !h.inRange(address) {
		// No audit event (a flood must not grow the chain), but one
		// access.authn_failed to the pre-authentication budget, which folds
		// a flood per client per second (issue 3341).
		browserapp.RecordSignInFailure(r, browserapp.SignInPlaneSealed,
			browserapp.SignInFailure{Reason: browserapp.SignInSourceNotAllowed})
		h.refuse(w, r, sealedAttempt{}, adminaccess.SealedRefusalSource, false)
		return
	}
	attempt := sealedAttempt{clientKey: browserapp.AttemptClientKey(address)}
	if _, err := h.attempts.Admit(ctx, browserapp.BrowserAttempt{
		ClientKey: attempt.clientKey, Stage: browserapp.BrowserAttemptSealedCredential,
	}); err != nil {
		if errors.Is(err, browserapp.ErrAttemptLimited) {
			// As the other sign-in limiters: one access.authn_throttled
			// under the limiter's own client key (issue 3341).
			browserapp.RecordSignInThrottled(r, browserapp.SignInPlaneSealed,
				browserapp.BrowserAttemptSealedCredential, attempt.clientKey)
			h.refuse(w, r, attempt, adminaccess.SealedRefusalLimited, false)
			return
		}
		h.unavailable(w, "the attempt limiter", err)
		return
	}
	submission, cause := parseSealedSubmission(form)
	if cause != "" {
		h.refuse(w, r, attempt, cause, true)
		return
	}
	candidate, err := h.store.LookupSealed(ctx, submission.selector)
	if cause := adminaccess.SealedRefusalOf(err); cause != "" {
		h.refuse(w, r, attempt, cause, true)
		return
	}
	if err != nil {
		h.unavailable(w, "the sealed credential lookup", err)
		return
	}
	attempt.candidate, attempt.credentialID = candidate, candidate.ID.String()
	match, busy, err := h.compare(candidate.Digest(), submission.verifier)
	switch {
	case busy:
		h.render(w, http.StatusTooManyRequests, sealedPageState{Busy: true})
		return
	case err != nil || !match:
		if err != nil {
			h.logger.WarnContext(ctx, "a sealed credential digest could not be compared", "err", err)
		}
		h.refuse(w, r, attempt, adminaccess.SealedRefusalMismatch, true)
		return
	}
	h.signIn(w, r, attempt, submission)
}

func (h *SealedHandler) signIn(w http.ResponseWriter, r *http.Request, attempt sealedAttempt, submission sealedSubmission) {
	now := h.clock()
	if err := adminaccess.SealedUsableAt(attempt.candidate.SealedCredential, now); err != nil {
		h.refuse(w, r, attempt, adminaccess.SealedRefusalOf(err), true)
		return
	}
	reason := submission.reason
	if reason == "" {
		if attempt.candidate.Reserved {
			// An unbound credential needs the person's name in the reason.
			h.refuse(w, r, attempt, adminaccess.SealedRefusalReason, true)
			return
		}
		reason = sealedDefaultReason
	}
	if !h.ready() {
		// The provisional grant interception is off: a role given under the
		// elevation would have nowhere to be recorded. The credential stays
		// unused.
		h.unavailable(w, "the provisional grant interception", errSealedNotReady)
		return
	}
	session, err := h.store.SignInSealed(r.Context(), SealedSignIn{
		Candidate: attempt.candidate, Reason: reason, At: now, CorrelationID: sealedCorrelationID(r.Context()),
	})
	if cause := adminaccess.SealedRefusalOf(err); cause != "" {
		h.refuse(w, r, attempt, cause, true)
		return
	}
	if err != nil {
		h.unavailable(w, "the sealed sign-in", err)
		return
	}
	h.headers(w)
	browsersession.SetSealedCookie(w, session.CookieValue, session.Elevation.ExpiresAt.Sub(now))
	h.logger.InfoContext(r.Context(), "sealed break-glass sign-in",
		"credential_id", attempt.credentialID, "elevation_id", session.Elevation.ID.String(),
		"user_id", session.Elevation.UserID, "level", session.Elevation.Level,
		"expires_at", session.Elevation.ExpiresAt)
	http.Redirect(w, r, SealedLandingPath, http.StatusSeeOther)
}

// compare runs the one comparison behind the concurrency limit. busy: the
// limit was full and nothing was compared.
func (h *SealedHandler) compare(digest, verifier string) (match, busy bool, err error) {
	select {
	case h.checks <- struct{}{}:
	default:
		return false, true, nil
	}
	defer func() { <-h.checks }()
	match, err = h.hasher.Matches(digest, verifier)
	return match, false, err
}

func (h *SealedHandler) inRange(address netip.Addr) bool {
	if len(h.ranges) == 0 {
		return true
	}
	address = address.Unmap()
	for _, prefix := range h.ranges {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

// refuse answers the one refusal page and logs the cause. audited: the
// limiter admitted the attempt, so it also writes the refusal's decision
// event (best effort: a failure is logged, the answer is the same).
func (h *SealedHandler) refuse(w http.ResponseWriter, r *http.Request, attempt sealedAttempt,
	cause adminaccess.SealedRefusal, audited bool,
) {
	ctx := r.Context()
	digest := ""
	if attempt.clientKey != "" {
		digest = h.clientDigest(attempt.clientKey)
	}
	h.logger.WarnContext(ctx, "sealed break-glass sign-in refused", "cause", string(cause),
		"client", digest, "credential_id", attempt.credentialID)
	if audited {
		refusal := adminaccess.SealedSignInRefusal{Cause: cause, ClientDigest: digest, At: h.clock(),
			CorrelationID: sealedCorrelationID(ctx)}
		refusal.CredentialID = attempt.candidate.ID
		if err := h.store.RecordRefusal(context.WithoutCancel(ctx), refusal); err != nil {
			h.logger.ErrorContext(ctx, "the refused sealed sign-in could not be recorded", "err", err)
		}
	}
	h.render(w, http.StatusUnauthorized, sealedPageState{Error: true})
}

func (h *SealedHandler) unavailable(w http.ResponseWriter, what string, err error) {
	h.logger.Error("sealed break-glass sign-in unavailable", "dependency", what, "err", err)
	h.render(w, http.StatusServiceUnavailable, sealedPageState{Error: true})
}

// clientDigest is a keyed digest of the client key: 128 bits of an
// HMAC-SHA-256, in hex. It groups one client's refusals without recording
// the address.
func (h *SealedHandler) clientDigest(clientKey string) string {
	mac := hmac.New(sha256.New, h.digestKey)
	_, _ = mac.Write([]byte(sealedClientDigestID))
	_, _ = mac.Write([]byte(clientKey))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// readForm reads the urlencoded body. A request that is not one answers
// 400/413/415 with the page's headers; it reached no check, so it is no
// refusal. A cross-origin submission is refused: the page signs in only
// from itself.
func (h *SealedHandler) readForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	h.headers(w)
	if origin := r.Header.Get("Origin"); origin != "" && !sameOrigin(origin, r) {
		writeProblem(w, http.StatusForbidden)
		return nil, false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeProblem(w, http.StatusUnsupportedMediaType)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSealedFormBytes)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeProblem(w, http.StatusRequestEntityTooLarge)
			return nil, false
		}
		writeProblem(w, http.StatusBadRequest)
		return nil, false
	}
	return r.PostForm, true
}

func sameOrigin(origin string, r *http.Request) bool {
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Host != "" && strings.EqualFold(parsed.Host, r.Host)
}

// sealedFields are the form's fields; any other, or one twice, is malformed.
var sealedFields = map[string]bool{"credential": true, "selector": true, "half1": true, "half2": true, "reason": true}

// parseSealedSubmission reads the credential, whole or as a selector and
// two halves, and the reason. A refusal here costs no lookup and no hash.
func parseSealedSubmission(form url.Values) (sealedSubmission, adminaccess.SealedRefusal) {
	values := map[string]string{}
	for key, items := range form {
		if !sealedFields[key] || len(items) != 1 {
			return sealedSubmission{}, adminaccess.SealedRefusalMalformed
		}
		values[key] = strings.TrimSpace(items[0])
	}
	// The textarea's maxlength counts characters, and a browser submits a
	// line break as CRLF: the limit is the elevation's, in characters, on
	// the text with LF line breaks.
	reason := strings.ReplaceAll(values["reason"], "\r\n", "\n")
	if utf8.RuneCountInString(reason) > adminaccess.MaxElevationReasonLength || !utf8.ValidString(reason) ||
		strings.ContainsFunc(reason, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t' }) {
		return sealedSubmission{}, adminaccess.SealedRefusalReason
	}
	whole, selector, first, second := values["credential"], values["selector"], values["half1"], values["half2"]
	for _, value := range []string{whole, selector, first, second} {
		if len(value) > maxSealedFieldBytes {
			return sealedSubmission{}, adminaccess.SealedRefusalMalformed
		}
	}
	split := selector != "" || first != "" || second != ""
	switch {
	case whole != "" && split, whole == "" && !split:
		return sealedSubmission{}, adminaccess.SealedRefusalMalformed
	case split:
		// A split credential needs the selector and BOTH halves.
		if selector == "" || first == "" || second == "" {
			return sealedSubmission{}, adminaccess.SealedRefusalMalformed
		}
		if !strings.HasPrefix(strings.ToLower(selector), adminaccess.SealedCredentialPrefix) {
			selector = adminaccess.SealedCredentialPrefix + selector
		}
		whole = selector + "." + first + second
	}
	parsedSelector, verifier, err := adminaccess.ParseSealedCredential(whole)
	if err != nil {
		return sealedSubmission{}, adminaccess.SealedRefusalMalformed
	}
	return sealedSubmission{selector: parsedSelector, verifier: verifier, reason: reason}, ""
}
