package middleware

// Authentication refusals become signals (ADR-0058 E2.2, #2358): one
// access.authn_failed per refusal branch, none for a dependency fault, one
// signal for a refusal that passes two writers, nothing the caller sent,
// and no refusal waits for the buffer.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const (
	sigSecret    = "authn-signal-secret"
	sigClientKey = "198.51.100.23"
	// sigToken is a credential the caller sends; it must never reach a
	// signal. Built at run time so no token-shaped literal is committed.
	sigTokenSuffix = "known-token-value-0123456789"
)

// sigProject is the project of the run token fixtures; sigOtherProject is another.
var (
	sigProject      = pid(42)
	sigOtherProject = pid(43)
)

func sigToken() string { return "tok_" + sigTokenSuffix }

type sigTokens func(context.Context, string) (auth.User, error)

func (f sigTokens) ValidateToken(ctx context.Context, token string) (auth.User, error) {
	return f(ctx, token)
}

type sigPrincipals func(context.Context, auth.User) (auth.User, error)

func (f sigPrincipals) ValidatePrincipal(ctx context.Context, user auth.User) (auth.User, error) {
	return f(ctx, user)
}

type sigFormSessions struct {
	user auth.User
	err  error
}

func (f sigFormSessions) AuthenticateFormSession(*http.Request) (auth.User, error) {
	return f.user, f.err
}

type sigRunTokens struct {
	user    auth.User
	binding runtoken.Binding
	err     error
}

func (v sigRunTokens) ValidateRunToken(context.Context, string, string) (auth.User, runtoken.Binding, error) {
	return v.user, v.binding, v.err
}

type sigInternalOBOTokens struct {
	user auth.User
	err  error
}

func (v sigInternalOBOTokens) ValidateOBO(ctx context.Context, _ string, _ objectids.ProjectID) (auth.User, context.Context, error) {
	return v.user, ctx, v.err
}

var acceptPrincipal = sigPrincipals(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })

func sigCookie(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(encoded))
	return encoded + "." + hex.EncodeToString(mac.Sum(nil))
}

// serveWithSink runs one request through Auth under cfg with sink on the
// request, as the production router does, and answers the recorder and
// whether the protected handler ran.
func serveWithSink(cfg AuthConfig, sink accesssignal.Sink, request *http.Request) (*httptest.ResponseRecorder, bool) {
	reached := false
	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(Auth(cfg))
		r.Get("/api/v2/things/{id}", func(w http.ResponseWriter, _ *http.Request) { reached = true; w.WriteHeader(http.StatusOK) })
		r.Get(surfaceRoute, func(w http.ResponseWriter, _ *http.Request) { reached = true; w.WriteHeader(http.StatusOK) })
	})
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(router, sink, sigClientKey).ServeHTTP(recorder, request)
	return recorder, reached
}

type authnCase struct {
	cfg     func() AuthConfig
	request func(t *testing.T, r *http.Request)
	path    string
	// want is the signalled reason; "" means no signal.
	want              string
	wantUser          objectids.UserID
	wantAuthenticated bool
	status            int
}

func authnCases() map[string]authnCase {
	base := func() AuthConfig { return AuthConfig{SessionSecret: sigSecret, PrincipalValidator: acceptPrincipal} }
	rejected := sigTokens(func(context.Context, string) (auth.User, error) {
		return auth.User{}, fmt.Errorf("%w: unknown", auth.ErrCredentialRejected)
	})
	cookie := func(value func(t *testing.T) string) func(*testing.T, *http.Request) {
		return func(t *testing.T, r *http.Request) {
			r.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: value(t)})
		}
	}
	signed := func(claims map[string]any) func(*testing.T) string {
		return func(t *testing.T) string { return sigCookie(t, sigSecret, claims) }
	}
	store := func(err error) func() AuthConfig {
		return func() AuthConfig {
			cfg := base()
			cfg.SessionStore = &stubSessionStore{err: err}
			return cfg
		}
	}
	serverSide := cookie(func(*testing.T) string { return ordinaryValue })
	bearer := func(value string) func(*testing.T, *http.Request) {
		return func(_ *testing.T, r *http.Request) { r.Header.Set("Authorization", value) }
	}
	inactive := sigPrincipals(func(context.Context, auth.User) (auth.User, error) {
		return auth.User{}, auth.ErrPrincipalInactive
	})
	unavailable := sigPrincipals(func(context.Context, auth.User) (auth.User, error) {
		return auth.User{}, errors.New("pool exhausted")
	})
	tokenUser := sigTokens(func(context.Context, string) (auth.User, error) {
		return auth.User{ID: objectids.TokenIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), AuthType: "token", CredentialKind: auth.CredentialKindToken}, nil
	})
	runToken := func(cfg AuthConfig, validator sigRunTokens) AuthConfig {
		cfg.RunTokens = &RunTokenScope{Audience: runtoken.AudienceArtifacts, Validator: validator,
			Project: func(*http.Request) string { return sigProject.String() }}
		return cfg
	}
	runUser := auth.User{ID: objectids.TokenIDFromTestNumber(9).String(), UserID: objectids.UserIDFromTestNumber(9).String(), AuthType: "token"}
	runBearer := bearer("Bearer " + runtoken.Prefix + sigTokenSuffix)
	internalOBO := func(cfg AuthConfig, project string, validator sigInternalOBOTokens) AuthConfig {
		cfg.InternalOBO = &InternalOBOScope{Validator: validator, Project: func(*http.Request) string { return project }}
		return cfg
	}
	oboBearer := bearer("Bearer " + internalOBOPrefix + sigTokenSuffix)
	resourceBearer := bearer("Bearer elnat_" + sigTokenSuffix)
	return map[string]authnCase{
		"resource token without its scope": {cfg: func() AuthConfig {
			c := base()
			c.Resources = resourceTokens(auth.User{ID: objectids.UserIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), NativeClientID: "c", CredentialKind: auth.CredentialKindMCP,
				CredentialScopes: []string{"project.mcp.agents"}}, nil, []string{"project.mcp.tools"})
			return c
		}, request: resourceBearer, want: reasonResourceScopeMissing, wantUser: objectids.UserIDFromTestNumber(31), wantAuthenticated: true, status: 403},
		"resource token on a route that is not the resource's": {cfg: func() AuthConfig {
			c := base()
			c.Resources = resourceTokens(auth.User{ID: objectids.UserIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), NativeClientID: "c", CredentialKind: auth.CredentialKindMCP,
				CredentialScopes: []string{"llm.invoke"}}, nil, nil)
			return c
		}, request: resourceBearer, want: reasonMCPTokenNotAccepted, status: 403},
		"resource token of another resource": {cfg: func() AuthConfig {
			c := base()
			c.Validator = errValidator{err: auth.ErrMCPTokenNotAccepted}
			c.Resources = resourceTokens(auth.User{}, auth.ErrMCPTokenNotAccepted, []string{"llm.invoke"})
			return c
		}, request: resourceBearer, want: reasonMCPTokenNotAccepted, status: 403},
		"no credential":          {cfg: base, status: 401},
		"session secret absent":  {cfg: func() AuthConfig { return AuthConfig{PrincipalValidator: acceptPrincipal} }, request: cookie(func(*testing.T) string { return "a.b" }), want: reasonSessionSecretAbsent, status: 401},
		"malformed cookie":       {cfg: base, request: cookie(func(*testing.T) string { return "no-dot" }), want: reasonSessionMalformed, status: 401},
		"foreign signature":      {cfg: base, request: cookie(func(t *testing.T) string { return sigCookie(t, "other", map[string]any{"uid": "6"}) }), want: reasonSessionBadSignature, status: 401},
		"expired cookie":         {cfg: base, request: cookie(signed(map[string]any{"uid": "6", "exp": time.Now().Add(-time.Minute).Unix()})), want: reasonSessionExpired, status: 401},
		"invalid subject":        {cfg: base, request: cookie(signed(map[string]any{"uid": "0", "exp": time.Now().Add(time.Hour).Unix()})), want: reasonSessionSubject, status: 401},
		"legacy cookie rejected": {cfg: func() AuthConfig { c := base(); c.RejectLegacySessionCookies = true; return c }, request: cookie(func(*testing.T) string { return "a.b" }), want: reasonLegacySessionRejected, status: 401},
		"server session unknown": {cfg: store(browsersession.ErrNotFound), request: serverSide, want: reasonServerSessionUnknown, status: 401},
		"server session revoked": {cfg: store(browsersession.ErrRevoked), request: serverSide, want: reasonServerSessionRevoked, status: 401},
		"server session expired": {cfg: store(browsersession.ErrExpired), request: serverSide, want: reasonServerSessionExpired, status: 401},
		"server session idle":    {cfg: store(browsersession.ErrIdle), request: serverSide, want: reasonServerSessionIdle, status: 401},
		"session store down":     {cfg: store(errors.New("connection refused")), request: serverSide, status: 503},
		"basic header malformed": {cfg: base, request: bearer("Basic %%%"), want: reasonAuthorizationHeaderMalformed, status: 401},
		"unsupported scheme":     {cfg: base, request: bearer("Digest x"), want: reasonAuthorizationSchemeUnsupported, status: 401},
		"token rejected":         {cfg: func() AuthConfig { c := base(); c.Validator = rejected; return c }, request: bearer("Bearer " + sigToken()), want: reasonTokenRejected, status: 401},
		"api key rejected":       {cfg: func() AuthConfig { c := base(); c.Validator = rejected; return c }, request: func(_ *testing.T, r *http.Request) { r.Header.Set("X-API-Key", sigToken()) }, want: reasonTokenRejected, status: 401},
		"no token validator":     {cfg: base, request: bearer("Bearer " + sigToken()), want: reasonTokenValidatorAbsent, status: 401},
		"device revoked":         {cfg: func() AuthConfig { c := base(); c.Validator = errValidator{err: auth.ErrDeviceRevoked}; return c }, request: bearer("Bearer " + sigToken()), want: reasonDeviceRevoked, status: 401},
		"legacy token format":    {cfg: func() AuthConfig { c := base(); c.Validator = errValidator{err: auth.ErrLegacyPATFormat}; return c }, request: bearer("Bearer " + sigToken()), want: reasonLegacyPATFormat, status: 401},
		"token store down": {cfg: func() AuthConfig {
			c := base()
			c.Validator = errValidator{err: auth.ErrCredentialValidationUnavailable}
			return c
		}, request: bearer("Bearer " + sigToken()), status: 503},
		"form session rejected": {cfg: func() AuthConfig {
			c := base()
			c.FormSessions = sigFormSessions{err: ErrFormSessionRejected}
			return c
		}, want: reasonFormSessionRejected, status: 401},
		"form session store down":    {cfg: func() AuthConfig { c := base(); c.FormSessions = sigFormSessions{err: errors.New("down")}; return c }, status: 503},
		"principal inactive":         {cfg: func() AuthConfig { c := base(); c.Validator = tokenUser; c.PrincipalValidator = inactive; return c }, request: bearer("Bearer " + sigToken()), want: reasonPrincipalInactive, wantUser: objectids.UserIDFromTestNumber(31), status: 401},
		"principal validator none":   {cfg: func() AuthConfig { return AuthConfig{Validator: tokenUser} }, request: bearer("Bearer " + sigToken()), want: reasonValidatorAbsent, wantUser: objectids.UserIDFromTestNumber(31), status: 401},
		"principal store down":       {cfg: func() AuthConfig { c := base(); c.Validator = tokenUser; c.PrincipalValidator = unavailable; return c }, request: bearer("Bearer " + sigToken()), status: 503},
		"run token off its audience": {cfg: base, request: runBearer, want: reasonRunTokenAudience, status: 403},
		"run token rejected": {cfg: func() AuthConfig {
			return runToken(base(), sigRunTokens{err: fmt.Errorf("%w: lease gone", auth.ErrCredentialRejected)})
		}, request: runBearer, want: reasonTokenRejected, status: 401},
		"run token store down": {cfg: func() AuthConfig {
			return runToken(base(), sigRunTokens{err: auth.ErrCredentialValidationUnavailable})
		}, request: runBearer, status: 503},
		"run token outside its scope is an authenticated refusal": {cfg: func() AuthConfig {
			return runToken(base(), sigRunTokens{user: runUser, binding: runtoken.Binding{ProjectID: sigOtherProject, ExecutionID: "exec-1"}})
		}, request: runBearer, want: reasonRunTokenScope, wantUser: objectids.UserIDFromTestNumber(9), wantAuthenticated: true, status: 403},
		"run token refused by the principal check": {cfg: func() AuthConfig {
			c := runToken(base(), sigRunTokens{user: runUser, binding: runtoken.Binding{ProjectID: sigProject, ExecutionID: "exec-1"}})
			c.PrincipalValidator = inactive
			return c
		}, request: runBearer, want: reasonPrincipalInactive, wantUser: objectids.UserIDFromTestNumber(9), status: 401},
		"internal OBO off its audience": {cfg: base, request: oboBearer, want: reasonInternalOBOAudience, status: 403},
		"internal OBO invalid project scope": {cfg: func() AuthConfig {
			return internalOBO(base(), "bad", sigInternalOBOTokens{})
		}, request: oboBearer, want: reasonInternalOBOScope, status: 403},
		"internal OBO rejected": {cfg: func() AuthConfig {
			return internalOBO(base(), sigProject.String(), sigInternalOBOTokens{err: fmt.Errorf("%w: invalid signature", auth.ErrCredentialRejected)})
		}, request: oboBearer, want: reasonInternalOBORejected, status: 401},
		"internal OBO store down": {cfg: func() AuthConfig {
			return internalOBO(base(), sigProject.String(), sigInternalOBOTokens{err: auth.ErrCredentialValidationUnavailable})
		}, request: oboBearer, status: 503},
	}
}

// TestEveryAuthenticationRefusalGivesExactlyOneSignal is the table over the
// refusal branches: one signal with the branch's reason, none for the
// dependency faults.
func TestEveryAuthenticationRefusalGivesExactlyOneSignal(t *testing.T) {
	for name, testCase := range authnCases() {
		t.Run(name, func(t *testing.T) {
			path := testCase.path
			if path == "" {
				path = "/api/v2/things/7"
			}
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if testCase.request != nil {
				testCase.request(t, request)
			}
			sink := &accesssignaltest.Recorder{}
			recorder, reached := serveWithSink(testCase.cfg(), sink, request)
			if reached || recorder.Code != testCase.status {
				t.Fatalf("status = %d reached = %v, want %d refused: %s", recorder.Code, reached, testCase.status, recorder.Body.String())
			}
			got := sink.Refusals()
			if testCase.want == "" {
				if len(got) != 0 {
					t.Fatalf("a dependency fault gave signals: %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("signals = %+v, want exactly one %q", got, testCase.want)
			}
			refusal := got[0]
			if refusal.Kind != accesssignal.KindAuthnFailed || refusal.Reason != testCase.want ||
				refusal.UserGUID != testCase.wantUser || refusal.Authenticated != testCase.wantAuthenticated ||
				refusal.ClientKey != sigClientKey || refusal.Plane == "" || refusal.Route != "/api/v2/things/{id}" {
				t.Fatalf("signal = %+v, want reason %q user %s authenticated %v", refusal, testCase.want, testCase.wantUser, testCase.wantAuthenticated)
			}
			if !authnSignalled[refusal.Reason] {
				t.Fatalf("reason %q signalled but its table row says no", refusal.Reason)
			}
		})
	}
}

// TestEveryRefusalReasonHasATableRow fails when the refusal writers can log
// a reason that has no row in authnSignalled: a reason constant of this
// package, or a constant passed to a writer.
func TestEveryRefusalReasonHasATableRow(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	constants := map[string]string{}
	var named []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ValueSpec:
				for index, name := range n.Names {
					if index < len(n.Values) {
						if literal, ok := n.Values[index].(*ast.BasicLit); ok && literal.Kind == token.STRING {
							constants[name.Name] = strings.Trim(literal.Value, `"`)
						}
					}
				}
			case *ast.CallExpr:
				fn, ok := n.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				// The reason argument of each writer.
				position := map[string]int{
					"logCredentialRefusal": 2, "logCredentialRefusalAs": 2, "logPrincipalRefusal": 2,
					"writeCredentialRefusal": 3, "signalAuthnRefusal": 2,
				}
				if at, ok := position[fn.Name]; ok && len(n.Args) > at {
					if ident, ok := n.Args[at].(*ast.Ident); ok {
						named = append(named, ident.Name)
					}
				}
			}
			return true
		})
	}
	rows := 0
	for name, value := range constants {
		if strings.HasPrefix(name, "reason") {
			rows++
			if _, ok := authnSignalled[value]; !ok {
				t.Errorf("reason constant %s (%q) has no row in authnSignalled", name, value)
			}
		}
	}
	for _, name := range named {
		value, isConstant := constants[name]
		if !isConstant {
			// A variable: it carries a reason constant checked above.
			continue
		}
		if _, ok := authnSignalled[value]; !ok {
			t.Errorf("%s (%q) is logged as a refusal and has no row in authnSignalled", name, value)
		}
	}
	if rows < 20 {
		t.Fatalf("found %d reason constants; the scan is not reading the package", rows)
	}
	for _, unsignalled := range []string{reasonServerSessionUnreadable, reasonTokenStoreUnavailable, reasonPrincipalUnavailable, reasonNoCredential} {
		if signalled, row := authnSignalled[unsignalled]; !row || signalled {
			t.Errorf("%q must have a row that says it does not signal", unsignalled)
		}
	}
}

// TestNoSignalHoldsACookieOrAToken: a hostile cookie name, a cookie value
// and a known token string never reach a recorded field.
func TestNoSignalHoldsACookieOrAToken(t *testing.T) {
	hostileName := "evil|name=x"
	rejected := sigTokens(func(context.Context, string) (auth.User, error) {
		return auth.User{}, auth.ErrCredentialRejected
	})
	for name, prepare := range map[string]func(*http.Request){
		"hostile cookie beside a refused API key": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: hostileName, Value: sigTokenSuffix})
			r.Header.Set("X-API-Key", sigToken())
		},
		"session cookie and bearer": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: hostileName, Value: sigTokenSuffix})
			r.Header.Set("Authorization", "Bearer "+sigToken())
		},
		"bad session cookie": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: sigTokenSuffix + ".00"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
			prepare(request)
			sink := &accesssignaltest.Recorder{}
			serveWithSink(AuthConfig{SessionSecret: sigSecret, Validator: rejected, PrincipalValidator: acceptPrincipal}, sink, request)
			got := sink.Refusals()
			if len(got) != 1 {
				t.Fatalf("signals = %+v", got)
			}
			serialized, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, planted := range []string{"evil", sigTokenSuffix, browsersession.CookieName} {
				if strings.Contains(string(serialized), planted) {
					t.Fatalf("signal holds %q: %s", planted, serialized)
				}
			}
			// The same through the production sink's Input.
			in, ok := securitysignal.DeriveAccessRefusalSignal(got[0])
			if !ok {
				t.Fatal("the sink refused the refusal")
			}
			input, _ := json.Marshal(in)
			for _, planted := range []string{"evil", sigTokenSuffix} {
				if strings.Contains(string(input), planted) {
					t.Fatalf("signal input holds %q: %s", planted, input)
				}
			}
		})
	}
}

// A refused sealed cookie that falls through to a refused ordinary request
// is two refusals: two signals with distinct event ids, each counted once.
func TestASealedFallThroughGivesTwoDistinctSignals(t *testing.T) {
	store := sealedStoreFixture()
	store.sealedErr = browsersession.ErrRevoked
	store.err = browsersession.ErrNotFound
	request := httptest.NewRequest(http.MethodGet, surfaceRoute, nil)
	request.AddCookie(&http.Cookie{Name: browsersession.SealedCookieName, Value: sealedValue})
	request.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: ordinaryValue})
	sink := &accesssignaltest.Recorder{}
	recorder, _ := serveWithSink(AuthConfig{PrincipalValidator: acceptPrincipal, SessionStore: store}, sink, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
	got := sink.Refusals()
	if len(got) != 2 || got[0].Plane != sourceSealed || got[0].Reason != reasonServerSessionRevoked ||
		got[1].Plane != sourceSession || got[1].Reason != reasonServerSessionUnknown {
		t.Fatalf("signals = %+v, want the sealed refusal then the session refusal", got)
	}
	first, ok1 := securitysignal.DeriveAccessRefusalSignal(got[0])
	second, ok2 := securitysignal.DeriveAccessRefusalSignal(got[1])
	if !ok1 || !ok2 || first.EventID == "" || first.EventID == second.EventID {
		t.Fatalf("event ids %q and %q, want two distinct ids", first.EventID, second.EventID)
	}
}

// Signals of an unauthenticated refusal take the pre-authentication budget;
// an authenticated run token's scope refusal takes the authenticated one.
func TestRefusalSignalsTakeTheBudgetOfTheirCaller(t *testing.T) {
	cases := authnCases()
	for name, wantAuthenticated := range map[string]bool{
		"token rejected": false, "principal inactive": false,
		"run token outside its scope is an authenticated refusal": true,
	} {
		testCase := cases[name]
		request := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
		if testCase.request != nil {
			testCase.request(t, request)
		}
		sink := &accesssignaltest.Recorder{}
		serveWithSink(testCase.cfg(), sink, request)
		got := sink.Refusals()
		if len(got) != 1 || got[0].Authenticated != wantAuthenticated ||
			securitysignal.BudgetOfRefusal(got[0]) != map[bool]securitysignal.Budget{false: securitysignal.BudgetPreAuth, true: securitysignal.BudgetAuthenticated}[wantAuthenticated] {
			t.Fatalf("%s: signals = %+v, want authenticated %v and its budget", name, got, wantAuthenticated)
		}
	}
}

// TestARefusalNeverWaitsForTheBuffer: with an ingest that never returns,
// 1 000 refused requests each answer inside the handler deadline.
func TestARefusalNeverWaitsForTheBuffer(t *testing.T) {
	sink, stalled := signaltest.StalledRefusalSink(t)
	cfg := AuthConfig{SessionSecret: sigSecret, PrincipalValidator: acceptPrincipal}
	const deadline = 2 * time.Second
	for index := 0; index < 1000; index++ {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
		request.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: "no-dot"})
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		done := make(chan int, 1)
		go func() {
			recorder, _ := serveWithSink(cfg, sink, request.WithContext(ctx))
			done <- recorder.Code
		}()
		select {
		case code := <-done:
			if code != http.StatusUnauthorized {
				t.Fatalf("request %d answered %d", index, code)
			}
		case <-ctx.Done():
			t.Fatalf("request %d did not answer inside %s", index, deadline)
		}
		cancel()
	}
	for wait := time.Now().Add(5 * time.Second); stalled.Begins.Load() == 0; {
		if time.Now().After(wait) {
			t.Fatal("the drain never tried to write: the stalled ingest was not exercised")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A reason without a table row signals nothing: it may be a dependency
// fault, and the row test catches the missing row (#2358 review).
func TestAReasonWithoutARowSignalsNothing(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
	request = request.WithContext(accesssignal.WithSink(request.Context(), sink))
	signalAuthnRefusal(request, sourceToken, "some_new_store_unavailable", authnRefusal{})
	signalAuthnRefusal(request, sourceToken, reasonTokenRejected, authnRefusal{})
	if got := sink.Refusals(); len(got) != 1 || got[0].Reason != reasonTokenRejected {
		t.Fatalf("signals = %+v, want only the token_rejected one", got)
	}
}

// A run token outside its scope whose principal has no positive user id is
// not an authenticated caller's refusal: no actor, pre-authentication budget.
func TestARunTokenScopeRefusalWithoutAUserIsPreAuthentication(t *testing.T) {
	cfg := AuthConfig{SessionSecret: sigSecret, PrincipalValidator: acceptPrincipal}
	cfg.RunTokens = &RunTokenScope{Audience: runtoken.AudienceArtifacts, Project: func(*http.Request) string { return sigProject.String() },
		Validator: sigRunTokens{user: auth.User{ID: "svc", UserID: "svc", AuthType: "token"}, binding: runtoken.Binding{ProjectID: sigOtherProject, ExecutionID: "exec-1"}}}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
	request.Header.Set("Authorization", "Bearer "+runtoken.Prefix+sigTokenSuffix)
	sink := &accesssignaltest.Recorder{}
	recorder, reached := serveWithSink(cfg, sink, request)
	got := sink.Refusals()
	if reached || recorder.Code != http.StatusForbidden || len(got) != 1 || got[0].Reason != reasonRunTokenScope ||
		got[0].UserGUID != (objectids.UserID{}) || got[0].Authenticated {
		t.Fatalf("status %d signals %+v, want one pre-authentication run_token_scope without a user", recorder.Code, got)
	}
}

// A request with no credential at all is routine signed-out traffic, not an
// authentication failure (owner decision on #3259): it raises no signal and
// uses no buffer budget, while a refused credential beside it does.
func TestARequestWithNoCredentialRaisesNoSignalAndUsesNoBudget(t *testing.T) {
	ingester := &countingIngester{}
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: ingester, DB: countingDB{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go buffer.Run(ctx)
	sink := securitysignal.AccessRefusalSignals{Buffer: buffer}
	cfg := AuthConfig{SessionSecret: sigSecret, PrincipalValidator: acceptPrincipal}
	for range 100 {
		recorder, reached := serveWithSink(cfg, sink, httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil))
		if reached || recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d reached = %v, want the 401 unchanged", recorder.Code, reached)
		}
	}
	// The control: one refused credential does reach the buffer.
	refused := httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil)
	refused.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: "no-dot"})
	serveWithSink(cfg, sink, refused)
	if err := buffer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ingester.count.Load(); got != 1 {
		t.Fatalf("the buffer took %d signals, want only the refused credential's one", got)
	}
	recorder := &accesssignaltest.Recorder{}
	serveWithSink(cfg, recorder, httptest.NewRequest(http.MethodGet, "/api/v2/things/7", nil))
	if got := recorder.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v, want none", got)
	}
}

type countingIngester struct{ count atomic.Int64 }

func (c *countingIngester) IngestBatch(_ context.Context, _ pgx.Tx, inputs []securitysignal.Input) ([]securitysignal.BatchResult, error) {
	c.count.Add(int64(len(inputs)))
	return make([]securitysignal.BatchResult, len(inputs)), nil
}

type countingTx struct{ pgx.Tx }

func (countingTx) Commit(context.Context) error   { return nil }
func (countingTx) Rollback(context.Context) error { return nil }

type countingDB struct{}

func (countingDB) Begin(context.Context) (pgx.Tx, error) { return countingTx{}, nil }
