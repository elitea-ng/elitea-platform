package main

import (
	"go/ast"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
)

// A Form-only deployment (an authentication configuration file, no single
// sign-on) composes no browser session manager, and its apimw.Auth still
// holds APPLICATION_SECRET_KEY. Its own sign-in issues the Form cookie, never
// a signed elitea_session cookie, so a signed one is a forgery or a leftover.
// With the switch at its default the shape refuses it (issue 2962); only an
// operator's explicit "false" admits it.
func TestAFormOnlyDeploymentRefusesTheLegacySignedCookie(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		reject bool
		want   int
	}{
		{name: "the default refuses it", reject: true, want: http.StatusUnauthorized},
		{name: "false admits it", reject: false, want: http.StatusOK},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			config := apiGroupAuthConfig(
				&authcomposition.FormGraph{},
				activePrincipals{},
				stubFormSessions{},
				nil,
				nil,
				browserSessionTestSecret,
				false, nil, testCase.reject)
			if config.RejectLegacySessionCookies != testCase.reject {
				t.Fatalf("RejectLegacySessionCookies = %v, want %v", config.RejectLegacySessionCookies, testCase.reject)
			}
			handler := apimw.Auth(config)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			request := httptest.NewRequest(http.MethodGet, "/api/v2/auth/info", nil)
			request.AddCookie(&http.Cookie{
				Name:  "elitea_session",
				Value: signedSessionCookie(t, browserSessionTestSecret, "00000000-0000-0000-0000-000000000001", time.Now().Add(time.Hour)),
			})
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != testCase.want {
				t.Fatalf("a signed elitea_session cookie = %d, want %d", recorder.Code, testCase.want)
			}
		})
	}
}

// main.go reads the browser session policy on every deployment shape and
// hands the switch to apiGroupAuthConfig, not from the manager: a Form-only
// deployment has no manager. A PolicyFromEnv call nested in an if block (the
// single sign-on block, where it was) would leave the switch off there and
// let a bad value through the boot.
func TestMainReadsTheSessionPolicyOnEveryShape(t *testing.T) {
	file := parseMainFile(t)
	var run *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "run" {
			run = fn
		}
	}
	if run == nil {
		t.Fatal("main.go has no run function")
	}
	topLevel := 0
	for _, statement := range run.Body.List {
		ast.Inspect(statement, func(node ast.Node) bool {
			if _, conditional := node.(*ast.IfStmt); conditional {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok && calleeName(call.Fun) == "PolicyFromEnv" {
				topLevel++
			}
			return true
		})
	}
	if topLevel != 1 {
		t.Fatalf("run calls browsersession.PolicyFromEnv %d times outside an if block, want 1", topLevel)
	}
	calls, passed := 0, 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || calleeName(call.Fun) != "apiGroupAuthConfig" {
			return true
		}
		calls++
		if last, ok := call.Args[len(call.Args)-1].(*ast.Ident); ok && last.Name == "rejectLegacySessionCookies" {
			passed++
		}
		return true
	})
	if calls == 0 || passed != calls {
		t.Fatalf("%d of %d apiGroupAuthConfig calls pass rejectLegacySessionCookies", passed, calls)
	}
}
