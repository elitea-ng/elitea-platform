package auth

// The same-site hop of a limited SAML sign-in (ADR-0059 decision 5, "Path 1"
// step 4; issue 3178).
//
// A limited sign-in renews the session that started it only when the end of
// the sign-in PRESENTS that session (issueOrStepUpBrowserSession). The OIDC
// callback is a top-level GET, so the browser sends the SameSite=Lax session
// cookie with it. The SAML ACS is a cross-site POST from the identity
// provider, and the browser withholds a Lax cookie from that request, so the
// ACS could not present the session and wrote a new one.
//
// When the signed request cookie binds a session and the ACS POST carries no
// session cookie, the ACS therefore does not read the assertion. It answers a
// small page that posts the same SAMLResponse and RelayState back to the ACS
// from this origin. That second POST is same-site, so the browser sends the
// session cookie with it, and the step-up runs unchanged on it:
//
//   - the condition "the callback presents the bound session" is the same;
//   - the first POST neither consumes the request cookie nor verifies the
//     assertion, so the assertion is verified and the login consumed exactly
//     once, on the second POST;
//   - the page posts a hop marker, and a POST that carries it never hops
//     again, so a browser that still sends no session cookie completes as an
//     ordinary sign-in (a new session) instead of looping;
//   - an unbound sign-in (ordinary, or limited with no live session at the
//     start) never hops.
//
// A hopped sign-in passes the ACS limiter (BrowserAttemptSAMLACS) twice, once
// per POST. That is known and harmless: the limit is per client address and
// far above what one person signing in reaches (two attempts in place of
// one), the first POST verifies nothing, and the hop marker allows only one
// extra POST per sign-in.
//
// The page reflects only the two form values the browser has just posted,
// escaped by html/template. It runs one static script, allowed by its hash,
// and offers a button for a browser that runs no script. It is never cached
// and sends no referrer.

import (
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// samlHopField marks the POST the hop page sends. Its value is ignored.
const samlHopField = "elitea_same_site"

// samlHopScript submits the page's one form.
const samlHopScript = `document.getElementById("hop").submit();`

// samlHopReportDirectives name the platform's CSP report endpoint, as the
// sign-in pages of internal/api/browserauth do.
// scripts/ci/check-csp-report-endpoint.mjs keeps it in step with them.
const samlHopReportDirectives = "report-uri /api/v2/telemetry/csp; report-to csp"

// samlHopReportingEndpoints is the header `report-to csp` names.
const samlHopReportingEndpoints = `csp="/api/v2/telemetry/csp"`

var samlHopPage = template.Must(template.New("saml-hop").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Signing in</title></head>
<body><form id="hop" method="post">
<input type="hidden" name="SAMLResponse" value="{{.Response}}">
{{if .RelayState}}<input type="hidden" name="RelayState" value="{{.RelayState}}">{{end}}
<input type="hidden" name="` + samlHopField + `" value="1">
<noscript><p>Select Continue to finish signing in.</p><button type="submit">Continue</button></noscript>
</form><script>` + samlHopScript + `</script></body></html>
`))

// samlHopPolicy allows the page's script by hash, its form to post to this
// origin only, and nothing else.
func samlHopPolicy() string {
	digest := sha256.Sum256([]byte(samlHopScript))
	return "default-src 'none'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) +
		"'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
}

// needsSameSiteHop reports whether an ACS POST must hop before the assertion
// is read: the login binds a session, the POST presents no session cookie,
// and it is not the hop itself. The form must be parsed.
func needsSameSiteHop(login samlLoginRequest, r *http.Request) bool {
	if !login.limited || login.sessionRef <= 0 || r.PostForm.Has(samlHopField) {
		return false
	}
	cookie, err := r.Cookie(browsersession.CookieName)
	return err != nil || cookie.Value == ""
}

// writeSameSiteHop answers the page that posts the assertion back from this
// origin.
func writeSameSiteHop(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	// The package's only setter of the policy (scripts/ci/check-csp-report-endpoint.mjs).
	header.Set("Content-Security-Policy", samlHopPolicy()+"; "+samlHopReportDirectives)
	header.Set("Reporting-Endpoints", samlHopReportingEndpoints)
	w.WriteHeader(http.StatusOK)
	// No action: the form posts to the address of this answer, the ACS the
	// identity provider posted to.
	if err := samlHopPage.Execute(w, struct{ Response, RelayState string }{
		Response: r.PostFormValue("SAMLResponse"), RelayState: r.PostFormValue("RelayState"),
	}); err != nil {
		slog.Warn("SAML: write the same-site hop page", "err", err)
	}
}
