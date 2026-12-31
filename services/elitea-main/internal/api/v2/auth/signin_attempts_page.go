package auth

// The page a person sees when the single-sign-on limiter refuses a sign-in
// start or answer (#5012).
//
// A company behind one address, all of whose people sign in within a minute,
// meets the per-client limit (authcomposition.DefaultSingleSignOnAttemptsPerMinute).
// The refusal is right, and the answer used to be a JSON error that a person
// reading a browser tab cannot use. A browser navigation (it asks for
// text/html) now gets a page that says what happens and tries again by itself
// after the time of Retry-After, so the person gets in without starting again:
//
//   - A begin or a callback is a GET. The page reloads itself (a meta refresh
//     with no address reloads this very URL). The limiter refuses before the
//     request is read, so the one-time code and the state of the callback are
//     still unused when the page comes back.
//   - The SAML assertion consumer service is a POST. A reload would be a GET,
//     so the page holds the posted assertion in a form and submits it again
//     from this origin, the way the same-site hop page does (saml_hop.go). It
//     is read here, bounded as the handler bounds it, and only on this
//     refusal path, where the handler goes no further.
//
// The retry waits a few seconds more than Retry-After, a different few for
// each person, so that the people a full window refused do not all come back
// in the same second and meet the limit again. Every retry is an attempt of
// the limiter like any other: the limit is not weakened, and a client that
// does not wait still meets it. An API client (no text/html in Accept) keeps
// the JSON answer.
//
// The page sets no Content-Security-Policy: the platform's other sign-in
// answers of this package set none either, and a second setter would break
// the one-setter rule of scripts/ci/check-csp-report-endpoint.mjs. It holds
// no external resource and no value that html/template does not escape.

import (
	"html/template"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// signInRetryJitterSeconds is the most seconds added to Retry-After before the
// page tries again. A test replaces the picker.
const signInRetryJitterSeconds = 5

var signInRetryJitter = func() int { return rand.IntN(signInRetryJitterSeconds + 1) }

type signInBusyPage struct {
	// Seconds is the wait the person is told and the page keeps.
	Seconds int
	// Again is the address of this request, for the link that tries now.
	Again string
	// Form is set for a POST: the posted fields to send again.
	Form                 bool
	Response, RelayState string
}

var signInBusyGet = template.Must(template.New("signin-busy-get").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="{{.Seconds}}">
<title>Many people are signing in</title></head>
<body>
<h1>Many people are signing in right now</h1>
<p>Sign-in is busy for a moment. This page tries again by itself in about {{.Seconds}} seconds. You do not need to do anything.</p>
<p><a href="{{.Again}}">Try again now</a></p>
</body></html>
`))

var signInBusyPost = template.Must(template.New("signin-busy-post").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Many people are signing in</title></head>
<body>
<h1>Many people are signing in right now</h1>
<p>Sign-in is busy for a moment. This page sends your sign-in again by itself in about {{.Seconds}} seconds. You do not need to do anything.</p>
<form id="retry" method="post" data-wait="{{.Seconds}}">
<input type="hidden" name="SAMLResponse" value="{{.Response}}">
{{if .RelayState}}<input type="hidden" name="RelayState" value="{{.RelayState}}">{{end}}
<input type="hidden" name="` + samlHopField + `" value="1">
<button type="submit">Try again now</button>
</form>
<script>var f=document.getElementById("retry");window.setTimeout(function(){f.submit();},Number(f.dataset.wait)*1000);</script>
</body></html>
`))

// wantsPage reports whether the caller is a browser navigation.
func wantsPage(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// writeSignInBusyPage answers a refused attempt with the page, and reports
// whether it did. It answers nothing, and the caller writes the JSON error,
// for a caller that is not a browser navigation, a method other than GET
// (or POST at the assertion consumer service), or a POST it cannot read.
func writeSignInBusyPage(w http.ResponseWriter, r *http.Request, stage browserapp.BrowserAttemptStage, retryAfter time.Duration) bool {
	if !wantsPage(r) {
		return false
	}
	page := signInBusyPage{Seconds: signInRetryWait(retryAfter)}
	tmpl := signInBusyGet
	switch {
	case r.Method == http.MethodGet:
		page.Again = r.URL.RequestURI()
	case r.Method == http.MethodPost && stage == browserapp.BrowserAttemptSAMLACS:
		r.Body = http.MaxBytesReader(w, r.Body, maxSAMLResponseBytes)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("SAMLResponse") == "" {
			return false
		}
		page.Form, tmpl = true, signInBusyPost
		page.Response, page.RelayState = r.PostForm.Get("SAMLResponse"), r.PostForm.Get("RelayState")
	default:
		return false
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusTooManyRequests)
	if err := tmpl.Execute(w, page); err != nil {
		slog.Warn("single sign-on: write the busy page", "stage", string(stage), "err", err)
	}
	return true
}

// signInRetryWait is the seconds the page waits: Retry-After rounded up, at
// least one, and the jitter.
func signInRetryWait(retryAfter time.Duration) int {
	seconds := int((min(retryAfter, browserapp.MaxBrowserAttemptRetryAfter) + time.Second - 1) / time.Second)
	return max(seconds, 1) + signInRetryJitter()
}
