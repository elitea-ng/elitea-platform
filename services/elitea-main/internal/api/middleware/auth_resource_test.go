package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// resourceTokens is a route group that reads `elnat_` tokens as the token of
// ONE resource: user is what its authenticator answers, authErr its refusal,
// and need the scopes the request needs (nil: no scope opens the route).
func resourceTokens(user auth.User, authErr error, need []string) *ResourceTokens {
	return &ResourceTokens{
		Prefix: "elnat_",
		Route: func(*http.Request) (ResourceRoute, bool) {
			return ResourceRoute{
				Source: SourceModelToken,
				Authenticate: func(*http.Request, string) (auth.User, bool, error) {
					return user, false, authErr
				},
				Scopes: need,
			}, true
		},
	}
}

func resourceAuth(cfg AuthConfig, request *http.Request) (*httptest.ResponseRecorder, *auth.User) {
	var seen *auth.User
	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(Auth(cfg))
		r.HandleFunc("/llm/v1/models", func(w http.ResponseWriter, r *http.Request) {
			user, _ := auth.UserFromContext(r.Context())
			seen = &user
			w.WriteHeader(http.StatusOK)
		})
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder, seen
}

func resourceRequest(header, value string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	request.Header.Set(header, value)
	return request
}

func mcpUser(scopes ...string) auth.User {
	return auth.User{ID: objectids.TokenIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), AuthType: "token", NativeClientID: "coding.client",
		CredentialKind: auth.CredentialKindMCP, CredentialScopes: scopes}
}

func resourceConfig(tokens *ResourceTokens) AuthConfig {
	return AuthConfig{
		Validator:          errValidator{err: auth.ErrMCPTokenNotAccepted},
		PrincipalValidator: acceptPrincipal,
		Resources:          tokens,
	}
}

// A scope only cuts: a token that holds one of the scopes the request needs
// is served, as the person, with the kind and the scopes the authenticator
// read.
func TestResourceTokenWithItsScopeIsServedAsTheMCPCredential(t *testing.T) {
	cfg := resourceConfig(resourceTokens(mcpUser("llm.invoke"), nil, []string{"llm.invoke"}))
	recorder, seen := resourceAuth(cfg, resourceRequest("Authorization", "Bearer elnat_x"))
	if recorder.Code != http.StatusOK || seen == nil {
		t.Fatalf("answer = %d %s", recorder.Code, recorder.Body.String())
	}
	if seen.CredentialKind != auth.CredentialKindMCP || seen.NativeClientID != "coding.client" ||
		len(seen.CredentialScopes) != 1 || seen.CredentialScopes[0] != "llm.invoke" {
		t.Fatalf("principal = %+v", *seen)
	}
}

// No scope at all means no access, never full access, and a missing scope is
// 403 insufficient_scope that names the scope (RFC 6750 section 3.1).
func TestResourceTokenWithoutItsScopeIsRefusedNamingIt(t *testing.T) {
	for name, scopes := range map[string][]string{
		"no scope at all":      nil,
		"an empty scope list":  {},
		"another resource's":   {"project.mcp.tools"},
		"an administration's":  {"admin:people_access:read"},
		"a lookalike":          {"llm.invoke.all", "LLM.INVOKE"},
		"the scope of a space": {"llm.invoke "},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := resourceConfig(resourceTokens(mcpUser(scopes...), nil, []string{"llm.invoke"}))
			recorder, seen := resourceAuth(cfg, resourceRequest("Authorization", "Bearer elnat_x"))
			if seen != nil || recorder.Code != http.StatusForbidden {
				t.Fatalf("answer = %d (reached = %v)", recorder.Code, seen != nil)
			}
			if got := recorder.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="llm.invoke"` {
				t.Fatalf("WWW-Authenticate = %q", got)
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(recorder.Body.Bytes(), &body) != nil || body.Error.Code != "native_auth.insufficient_scope" {
				t.Fatalf("body = %s", recorder.Body.String())
			}
		})
	}
}

// The token is read only as `Authorization: Bearer`. In X-API-Key and as Basic
// it goes to the general validator, which refuses every session that has an
// audience, so nothing about the resource route widens where the token works.
func TestResourceTokenIsReadOnlyFromTheBearerHeader(t *testing.T) {
	cfg := resourceConfig(resourceTokens(mcpUser("llm.invoke"), nil, []string{"llm.invoke"}))
	for name, request := range map[string]*http.Request{
		"X-API-Key": resourceRequest("X-API-Key", "elnat_x"),
		"Basic":     resourceRequest("Authorization", "Basic ZWxuYXRfeDp4"),
	} {
		recorder, seen := resourceAuth(cfg, request)
		if seen != nil || recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "auth.mcp_token_not_accepted") {
			t.Errorf("%s: answer = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

// A group that did not opt in, and a resource that is closed, leave the token
// to the general validator: the answer is the one it has always been.
func TestResourceTokenIsRefusedWhereTheRouteDoesNotReadIt(t *testing.T) {
	closed := &ResourceTokens{Prefix: "elnat_", Route: func(*http.Request) (ResourceRoute, bool) { return ResourceRoute{}, false }}
	for name, tokens := range map[string]*ResourceTokens{"no resource tokens": nil, "a closed resource": closed} {
		recorder, seen := resourceAuth(resourceConfig(tokens), resourceRequest("Authorization", "Bearer elnat_x"))
		if seen != nil || recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "auth.mcp_token_not_accepted") {
			t.Errorf("%s: answer = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

// A token with no audience (an `app` session) is left to the general path.
func TestResourceTokenWithNoAudienceCarriesOn(t *testing.T) {
	tokens := &ResourceTokens{Prefix: "elnat_", Route: func(*http.Request) (ResourceRoute, bool) {
		return ResourceRoute{Authenticate: func(*http.Request, string) (auth.User, bool, error) {
			return auth.User{}, true, nil
		}, Scopes: []string{"llm.invoke"}}, true
	}}
	cfg := resourceConfig(tokens)
	cfg.Validator = sigTokens(func(context.Context, string) (auth.User, error) {
		return auth.User{ID: objectids.TokenIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), AuthType: "token", NativeClientID: "dev.elitea.app"}, nil
	})
	recorder, seen := resourceAuth(cfg, resourceRequest("Authorization", "Bearer elnat_x"))
	if recorder.Code != http.StatusOK || seen == nil || seen.CredentialKind != auth.CredentialKindNative {
		t.Fatalf("answer = %d, principal = %+v", recorder.Code, seen)
	}
}

// The kill switches are read on every call: a person who is no longer active,
// a session that ended and a project the person left each end the request
// before any scope is looked at.
func TestResourceTokenRefusalsFollowTheCause(t *testing.T) {
	cases := map[string]struct {
		authErr   error
		principal error
		status    int
	}{
		"the session was revoked":       {authErr: auth.ErrDeviceRevoked, status: http.StatusUnauthorized},
		"the access token expired":      {authErr: auth.ErrCredentialRejected, status: http.StatusUnauthorized},
		"the person left the project":   {authErr: errors.Join(auth.ErrCredentialRejected), status: http.StatusUnauthorized},
		"the store did not answer":      {authErr: auth.ErrCredentialValidationUnavailable, status: http.StatusServiceUnavailable},
		"the token is of another route": {authErr: auth.ErrMCPTokenNotAccepted, status: http.StatusForbidden},
		"the person is suspended":       {principal: auth.ErrPrincipalInactive, status: http.StatusUnauthorized},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := resourceConfig(resourceTokens(mcpUser("llm.invoke"), c.authErr, []string{"llm.invoke"}))
			if c.principal != nil {
				cfg.PrincipalValidator = sigPrincipals(func(context.Context, auth.User) (auth.User, error) { return auth.User{}, c.principal })
			}
			recorder, seen := resourceAuth(cfg, resourceRequest("Authorization", "Bearer elnat_x"))
			if seen != nil || recorder.Code != c.status {
				t.Fatalf("answer = %d (reached = %v), want %d", recorder.Code, seen != nil, c.status)
			}
		})
	}
}

// An authenticator that answers a principal that is not an MCP client's is a
// composition error, and the request is refused.
func TestResourceTokenOfAnotherKindOfPrincipalIsRefused(t *testing.T) {
	for name, user := range map[string]auth.User{
		"a personal access token": {ID: objectids.TokenIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), CredentialKind: auth.CredentialKindToken, NativeClientID: "c"},
		"an mcp principal with no client": {ID: objectids.TokenIDFromTestNumber(31).String(), UserID: objectids.UserIDFromTestNumber(31).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), CredentialKind: auth.CredentialKindMCP,
			CredentialScopes: []string{"llm.invoke"}},
	} {
		recorder, seen := resourceAuth(resourceConfig(resourceTokens(user, nil, []string{"llm.invoke"})), resourceRequest("Authorization", "Bearer elnat_x"))
		if seen != nil || recorder.Code != http.StatusForbidden {
			t.Errorf("%s: answer = %d", name, recorder.Code)
		}
	}
}
