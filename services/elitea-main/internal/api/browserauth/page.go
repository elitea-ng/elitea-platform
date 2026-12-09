package browserauth

// What the two sign-in pages share: the SSO page (`GET /auth/login`,
// chooser.go) and the Form page (`GET /auth/form/login`, handler.go).
//
// # Presentation
//
// One stylesheet (templates/auth.css) in the Elitea AI brand tokens, with a
// light ("Paper") and a dark ("Ink") scheme, and the shared markup in
// templates/partials.html. The page is flat: no decorative art. The built-in
// logo is inline SVG. The only load is the brand fonts, from the web app's
// same-origin /app/brand/fonts/ (`font-src 'self'`); if they do not load, the
// system UI font shows. Nothing loads from another origin.
//
// # The colour scheme
//
// The web app keeps its colour mode in localStorage under `el-mode` ("light",
// "dark" or "system"). The page reads the same key before first paint with a
// small inline script (templates/theme.js) and sets `data-el-scheme` on
// <html> for an explicit choice; otherwise — "system", an unknown value, no
// value, or no script at all — the stylesheet follows `prefers-color-scheme`,
// which also tracks a live change of the OS setting. With script, a button
// cycles the mode and writes it back under the same key.
//
// # The CSP
//
// `default-src 'none'`. The stylesheet and the script are each admitted by
// their SHA-256, computed here from the bytes embedded in this binary and
// written verbatim into the page; the brand stylesheet, when a pack states
// one, adds its own hash (branding.go). No 'unsafe-inline', ever. The served
// policy ends with the report endpoint (ADR-0058 E9.9b), and the page sends
// the Reporting-Endpoints header it names: setAuthPagePolicy adds both.

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
)

//go:embed templates/auth.css
var authStyleSource string

//go:embed templates/theme.js
var authScriptSource string

//go:embed templates/partials.html
var authPartialsSource string

var (
	authStyleCSPSource  = cspHashSource(authStyleSource)
	authScriptCSPSource = cspHashSource(authScriptSource)
)

// cspHashSource is the CSP hash source that admits exactly content.
func cspHashSource(content string) string {
	digest := sha256.Sum256([]byte(content))
	return "'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
}

// parseAuthPage parses one sign-in page with the shared partials.
func parseAuthPage(name, source string) (*template.Template, error) {
	page, err := template.New(name).Parse(source)
	if err != nil {
		return nil, err
	}
	return page.Parse(authPartialsSource)
}

// authPageStyle and authPageScript are the embedded sources as the template
// renders them. Both are compiled into this binary.
func authPageStyle() template.CSS { return template.CSS(authStyleSource) } //nolint:gosec // compiled into this binary

func authPageScript() template.JS { return template.JS(authScriptSource) } //nolint:gosec // compiled into this binary

// authPageCSP is a sign-in page's policy. formAction is the page's
// `form-action` source list; brandStyleSource is the brand stylesheet's hash
// source, "" when the page has none.
func authPageCSP(formAction, brandStyleSource string) string {
	styleSources := authStyleCSPSource
	if brandStyleSource != "" {
		styleSources += " " + brandStyleSource
	}
	return "default-src 'none'; base-uri 'none'; form-action " + formAction + "; frame-ancestors 'none'; " +
		"img-src 'self'; font-src 'self'; script-src " + authScriptCSPSource + "; style-src " + styleSources
}

// authPageReportDirectives name where a browser sends a report of a blocked
// load (ADR-0058 E9.9b): `report-uri` for browsers that read only it,
// `report-to` for those that read the Reporting-Endpoints header. The path is
// relative, so it resolves to the origin the page is served from, where the
// route of E9.9a receives it. The admin console (internal/api/adminui) and
// the web application's nginx policy carry the same pair, and
// scripts/ci/check-csp-report-endpoint.mjs keeps the three in step.
const authPageReportDirectives = "report-uri /api/v2/telemetry/csp; report-to csp"

// authPageReportingEndpoints is the Reporting-Endpoints header the
// `report-to csp` directive names.
const authPageReportingEndpoints = `csp="/api/v2/telemetry/csp"`

// setAuthPagePolicy sets a response's policy with the report endpoint
// appended, and the Reporting-Endpoints header its `report-to` names. It is
// the package's only setter of Content-Security-Policy (the sign-in pages,
// the sealed page and the default headers of every other answer), so no
// policy this package serves goes without the endpoint.
func setAuthPagePolicy(header http.Header, policy string) {
	header.Set("Content-Security-Policy", policy+"; "+authPageReportDirectives)
	header.Set("Reporting-Endpoints", authPageReportingEndpoints)
}
