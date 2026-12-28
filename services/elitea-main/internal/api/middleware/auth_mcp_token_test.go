package middleware_test

// An admin MCP token is not an API key (ADR-0064 decision 4, "New credential
// kind"; story F.2). The legacy X-API-Key header carries no audience, so a
// token whose kind is `mcp` is refused on it before any route reads the
// principal; the personal access token that shares the header is unaffected.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type acceptEveryPrincipal struct{}

func (acceptEveryPrincipal) ValidatePrincipal(_ context.Context, principal auth.User) (auth.User, error) {
	return principal, nil
}

func tokenAs(t *testing.T, header string, user auth.User) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	reached := false
	handler := apimw.Auth(apimw.AuthConfig{
		Validator:          acceptEveryToken{user: user},
		PrincipalValidator: acceptEveryPrincipal{},
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	request := httptest.NewRequest(http.MethodGet, "/api/v2/anything", nil)
	if header == "Authorization" {
		request.Header.Set(header, "Bearer a-key")
	} else {
		request.Header.Set(header, "a-key")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response, reached
}

func TestAnMCPTokenIsRefusedOnTheAPIKeyAndBearerHeaders(t *testing.T) {
	for _, header := range []string{"X-API-Key", "Authorization"} {
		t.Run(header, func(t *testing.T) { mcpTokenRefused(t, header) })
	}
}

func mcpTokenRefused(t *testing.T, header string) {
	response, reached := tokenAs(t, header, auth.User{
		ID: objectids.TokenIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), AuthType: "token", CredentialKind: auth.CredentialKindMCP,
	})
	if reached {
		t.Fatal("an admin MCP token authenticated a request on " + header)
	}
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != string(faults.AuthMcpTokenNotAccepted) {
		t.Fatalf("code = %q, want %q", body.Error.Code, faults.AuthMcpTokenNotAccepted)
	}
}

func TestAPersonalAccessTokenStillWorksOnTheAPIKeyHeader(t *testing.T) {
	response, reached := tokenAs(t, "X-API-Key", auth.User{
		ID: objectids.TokenIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), AuthType: "token", CredentialKind: auth.CredentialKindToken,
	})
	if !reached || response.Code != http.StatusOK {
		t.Fatalf("a personal access token on X-API-Key: reached=%v status=%d", reached, response.Code)
	}
}
