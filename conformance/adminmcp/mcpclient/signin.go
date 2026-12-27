package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/browser"
	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/client"
)

// SignIn is one authorization: who signs in on the page, what the client
// asks for and what the person ticks.
type SignIn struct {
	// Browser is the person's browser profile. Its cookies stay: the next
	// sign-in of the same person finds the page signed in, and the console
	// calls of the suite ride the same session.
	Browser *browser.Browser
	// Persona is the subject the identity provider mock signs in.
	Persona string
	// Request is the `scope` the client asks for ("" asks for none: the page
	// then offers its defaults).
	Request []string
	// Grant is what the person leaves ticked. Nil ticks what the page offers
	// by default.
	Grant []string
	// GrantAll ticks every box the page offers, the write scopes included. It
	// takes the place of Grant.
	GrantAll bool
	// SessionName is the name the person gives the session.
	SessionName string
}

// Authorization is how a sign-in ended.
type Authorization struct {
	// Offered are the scopes the consent page offers as boxes.
	Offered []string
	// Consents is the number of consent pages answered.
	Consents int
	// Code and Verifier are set when the client received a code.
	Code     string
	Verifier string
	// RedirectURI is the loopback address of this sign-in.
	RedirectURI string
	// Final is the last page when no code arrived.
	Final *browser.Page
}

// ErrNoCode is the end of a sign-in that did not reach the client's redirect
// address: the page stopped it.
var ErrNoCode = errors.New("the sign-in did not reach the client's redirect address")

// loopback is the client's redirect address: a listener on 127.0.0.1 on a free
// port (RFC 8252 section 7.3).
type loopback struct {
	listener net.Listener
	server   *http.Server
	arrived  chan url.Values
}

func startLoopback() (*loopback, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	lb := &loopback{listener: listener, arrived: make(chan url.Values, 4)}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		select {
		case lb.arrived <- r.URL.Query():
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Signed in. You can close this window."))
	})
	lb.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = lb.server.Serve(listener) }()
	return lb, nil
}

func (lb *loopback) redirectURI() string {
	return "http://" + lb.listener.Addr().String() + "/callback"
}

func (lb *loopback) close() { _ = lb.server.Close() }

func (lb *loopback) take() (url.Values, bool) {
	select {
	case values := <-lb.arrived:
		return values, true
	default:
		return nil, false
	}
}

// Authorize runs the browser half of the native sign-in for an `mcp` client:
// the authorization endpoint with PKCE (S256) and `resource`, the sign-in the
// deployment asks for, the consent page, and the redirect to the client's
// loopback address, whose state and iss it checks. A sign-in that the page
// stopped (a refusal, a consent with nothing to offer) is ErrNoCode with the
// facts in the Authorization.
func (a *Agent) Authorize(ctx context.Context, found Discovery, in SignIn) (Authorization, error) {
	var done Authorization
	lb, err := startLoopback()
	if err != nil {
		return done, err
	}
	defer lb.close()
	done.RedirectURI = lb.redirectURI()
	done.Verifier = client.NewVerifier()
	state := client.NewState()
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {a.ClientID},
		"redirect_uri":          {done.RedirectURI},
		"state":                 {state},
		"code_challenge":        {client.S256Challenge(done.Verifier)},
		"code_challenge_method": {"S256"},
		"resource":              {a.Resource()},
	}
	if len(in.Request) > 0 {
		query.Set("scope", strings.Join(in.Request, " "))
	}
	b := in.Browser
	result, err := b.Navigate(ctx, http.MethodGet, found.AuthorizationEndpoint+"?"+query.Encode(), nil)
	strategies := []browser.Strategy{browser.Chooser("oidc"), browser.OIDCMock(in.Persona)}
	for steps := 0; steps < 25; steps++ {
		if err != nil {
			return done, fmt.Errorf("sign-in: %w", err)
		}
		if values, arrived := lb.take(); arrived {
			return a.verifyCallback(found, state, values, done)
		}
		if result.Callback != nil {
			return done, fmt.Errorf("sign-in ended at %s: not the loopback address", result.Callback.Scheme)
		}
		page := result.Page
		if err := a.Secrets.Scan("a page of the sign-in ("+page.URL.Path+")", page.Body); err != nil {
			return done, err
		}
		step, answered := browser.Step{}, false
		for _, strategy := range strategies {
			if step, answered = strategy(page); answered {
				break
			}
		}
		if !answered {
			if form, has := browser.ConsentForm(page); has {
				step, answered = a.answerConsent(&done, form, in)
			}
		}
		if !answered && len(page.Forms) == 1 && page.Forms[0].AutoSubmit() {
			step, answered = browser.Step{Form: &page.Forms[0]}, true
		}
		if !answered {
			done.Final = page
			return done, fmt.Errorf("%w: %s", ErrNoCode, describe(page))
		}
		if done.Consents > 1 {
			done.Final = page
			return done, fmt.Errorf("%w: the consent page came back after an answer: %s", ErrNoCode, describe(page))
		}
		if step.Link != "" {
			result, err = b.Navigate(ctx, http.MethodGet, step.Link, nil)
			continue
		}
		result, err = b.Submit(ctx, page, *step.Form, step.Values, step.Button)
	}
	return done, errors.New("sign-in did not finish in 25 pages")
}

// answerConsent reads what the page offers and answers it as the person does:
// the boxes named in Grant, the session name, Allow.
func (a *Agent) answerConsent(done *Authorization, form browser.Form, in SignIn) (browser.Step, bool) {
	offered, defaults := OfferedScopes(form)
	done.Offered = offered
	allow, ok := form.Button("decision", "allow")
	if !ok {
		return browser.Step{}, false
	}
	grant := in.Grant
	if grant == nil {
		grant = defaults
	}
	if in.GrantAll {
		grant = offered
	}
	values := url.Values{"scope": slices.Clone(grant)}
	if in.SessionName != "" {
		values.Set("device_name", in.SessionName)
	}
	done.Consents++
	return browser.Step{Form: &form, Values: values, Button: allow}, true
}

// OfferedScopes are the scope boxes of a consent form: every one, and the
// ones that are ticked as the page opens.
func OfferedScopes(form browser.Form) (offered, ticked []string) {
	for _, field := range form.Fields {
		if field.Name != "scope" || field.Type != "checkbox" {
			continue
		}
		offered = append(offered, field.Value)
	}
	// The headless browser does not keep `checked`; the page's own defaults
	// are what the consent page of the stack ticks: the read scopes.
	for _, scope := range offered {
		if strings.HasSuffix(scope, ":read") {
			ticked = append(ticked, scope)
		}
	}
	return offered, ticked
}

func (a *Agent) verifyCallback(found Discovery, state string, values url.Values, done Authorization) (Authorization, error) {
	callback := client.ParseCallback(&url.URL{RawQuery: values.Encode()})
	if err := callback.Verify(state, found.Issuer); err != nil {
		return done, fmt.Errorf("authorization response: %w", err)
	}
	a.Secrets.Add(callback.Code)
	done.Code = callback.Code
	return done, nil
}

// describe is a page for a failure message: its address without a query, its
// status and the first of its text. No page of the sign-in holds a credential
// (each is scanned), and the query of a callback is never printed.
func describe(page *browser.Page) string {
	text := strings.Join(strings.Fields(string(page.Body)), " ")
	if len(text) > 400 {
		text = text[:400] + "..."
	}
	return fmt.Sprintf("%s %s -> HTTP %d, %d form(s): %s", page.Method, page.URL.Path, page.Status, len(page.Forms), text)
}
