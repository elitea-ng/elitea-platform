package browserauth

// The two pages of the native authorization flow (ADR-0025 WP2): the one-line
// confirmation a user answers after the existing browser sign-in, and the error
// page every refusal that must NOT redirect renders (an unknown client or
// redirect URI is the open-redirect barrier: never a redirect).
//
// They live here, beside the sign-in pages, because they share the partials,
// the stylesheet and the brand under the same CSP discipline (page.go,
// branding.go): `default-src 'none'`, the stylesheet, the theme script and the
// brand stylesheet each admitted by hash.

import (
	"bytes"
	"context"
	_ "embed"
	"html/template"
	"net/http"
)

//go:embed templates/native_consent.html
var nativeConsentTemplateSource string

//go:embed templates/native_error.html
var nativeErrorTemplateSource string

var (
	nativeConsentTemplate = template.Must(parseAuthPage("native_consent", nativeConsentTemplateSource))
	nativeErrorTemplate   = template.Must(parseAuthPage("native_error", nativeErrorTemplateSource))
)

// NativeConsent is what the confirmation page shows. Every value is escaped by
// html/template; DeviceName is the client's CLAIM and the page words it so.
type NativeConsent struct {
	ClientName string
	ClientID   string
	Email      string
	DeviceName string
	Platform   string
	// Origin is the deployment origin, shown in a muted line: a user who
	// reached a phishing deployment has a chance to notice.
	Origin string
	// Action is the decision route; Request is the authorize handle; UserID
	// is the principal at render time, compared again on submit.
	Action  string
	Request string
	UserID  string
	// SwitchAccountURL signs out and comes back here.
	SwitchAccountURL string
	// FormAction is the redirect target's CSP source (`scheme:` or the two
	// loopback hosts): the decision POST answers with a 302 to the app, and
	// browsers enforce form-action on that redirect.
	FormAction string
	// Resource is what an MCP client asks for, nil for an app.
	Resource *NativeResourceConsent
}

// NativeResourceConsent is the part of the page for a client that signs in for
// one protected resource. The page names no endpoint and no scope of its own.
type NativeResourceConsent struct {
	Title string
	URI   string
	// Groups are the scopes the person can grant. None offers no approval.
	Groups []NativeScopeGroup
	Notes  []string
	// Notice says what to correct in an answer that was not accepted.
	Notice string
	// Paragraph says what the client asks for on this resource, in words. The
	// resource's own server writes it; the page has no sentence about any
	// resource.
	Paragraph string
	// Lifetime says how long the session lasts and how to end it.
	Lifetime string
	// Nothing is shown in place of the scopes when none can be granted.
	Nothing string
	// CSRF is the token the answer must return, "" for a resource whose
	// answer is held to no token.
	CSRF string
	// ProjectLabel and Projects are the choice of a project, empty for a
	// resource that asks for none.
	ProjectLabel string
	Projects     []NativeProject
}

// NativeProject is one project the person can choose.
type NativeProject struct {
	// ID is the project id as it is posted.
	ID       string
	Name     string
	Selected bool
}

// NativeScopeGroup is one heading and its scopes.
type NativeScopeGroup struct {
	Title  string
	Scopes []NativeScope
}

// NativeScope is one scope the person can grant.
type NativeScope struct {
	Name    string
	Label   string
	Checked bool
	// Requested: the client asked for it.
	Requested bool
}

type nativeConsentPage struct {
	NativeConsent
	Style  template.CSS
	Script template.JS
	Brand  loginBrand
}

type nativeErrorPage struct {
	Message string
	// LinkURL is a same-origin way on, "" for none.
	LinkText string
	LinkURL  string
	Style    template.CSS
	Script   template.JS
	Brand    loginBrand
}

// NativePages renders both pages with the deployment's brand.
type NativePages struct {
	brand BrandSource
}

// NewNativePages builds the renderer. brand may be nil (default presentation).
func NewNativePages(brand BrandSource) *NativePages {
	return &NativePages{brand: brand}
}

func (p *NativePages) currentBrand(ctx context.Context) loginBrand {
	if p == nil || p.brand == nil {
		return defaultLoginBrand()
	}
	snapshot := p.brand.Current(ctx)
	if snapshot.Pack == nil {
		return defaultLoginBrand()
	}
	return loginBrandFromPack(snapshot.Pack)
}

// RenderConsent writes the confirmation page with status 200, or 422 when it
// asks for a correction.
func (p *NativePages) RenderConsent(w http.ResponseWriter, r *http.Request, consent NativeConsent) {
	brand := p.currentBrand(r.Context())
	var body bytes.Buffer
	if err := nativeConsentTemplate.Execute(&body, nativeConsentPage{
		NativeConsent: consent,
		Style:         authPageStyle(),
		Script:        authPageScript(),
		Brand:         brand,
	}); err != nil {
		writeProblem(w, http.StatusServiceUnavailable)
		return
	}
	formAction := "'self'"
	if consent.FormAction != "" {
		formAction += " " + consent.FormAction
	}
	status := http.StatusOK
	if consent.Resource != nil && consent.Resource.Notice != "" {
		status = http.StatusUnprocessableEntity
	}
	writeNativePage(w, status, authPageCSP(formAction, brand.StyleSource), consentReferrerPolicy, body.Bytes())
}

// consentReferrerPolicy is the consent page's Referrer-Policy, and it is NOT
// the `no-referrer` every other auth page sends. Under `no-referrer` a browser
// serialises the Origin of a POST as "null" (Fetch, "serializing a request
// origin"), and the decision handler refuses "null" by design (defence in
// depth against a cross-site POST). So with `no-referrer` every Continue from
// a real browser was answered 403 "The answer did not come from this server's
// page" -- Chromium and WebKit both, found by the settings.devices journey;
// the Go conformance client sends no Origin, so it never saw it. The page's
// `<meta name="referrer">` (templates/native_consent.html) says the same: a
// meta overrides this header, and the shared auth-page head says no-referrer.
// `same-origin` sends the real Origin on the same-origin decision POST and
// still sends NO Referer on any cross-origin request, so the request handle
// in this page's URL never reaches the app's redirect URI.
const consentReferrerPolicy = "same-origin"

// RenderError writes the error page with the given status.
func (p *NativePages) RenderError(w http.ResponseWriter, r *http.Request, status int, message string) {
	p.RenderErrorWithLink(w, r, status, message, "", "")
}

// RenderErrorWithLink is RenderError with a same-origin link to go on with.
func (p *NativePages) RenderErrorWithLink(w http.ResponseWriter, r *http.Request, status int, message, linkText, linkURL string) {
	brand := p.currentBrand(r.Context())
	var body bytes.Buffer
	if err := nativeErrorTemplate.Execute(&body, nativeErrorPage{
		Message:  message,
		LinkText: linkText,
		LinkURL:  linkURL,
		Style:    authPageStyle(),
		Script:   authPageScript(),
		Brand:    brand,
	}); err != nil {
		writeProblem(w, http.StatusServiceUnavailable)
		return
	}
	writeNativePage(w, status, authPageCSP("'none'", brand.StyleSource), "no-referrer", body.Bytes())
}

func writeNativePage(w http.ResponseWriter, status int, csp, referrerPolicy string, body []byte) {
	chooserHeaders(w)
	w.Header().Set("Referrer-Policy", referrerPolicy)
	setAuthPagePolicy(w.Header(), csp)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
