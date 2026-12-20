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
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type acceptEveryPrincipal struct{}

func (acceptEveryPrincipal) ValidatePrincipal(_ context.Context, principal auth.User) (auth.User, error) {
	return principal, nil
}

func apiKeyAs(t *testing.T, user auth.User) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	reached := false
	handler := apimw.Auth(apimw.AuthConfig{
		Validator:          acceptEveryToken{user: user},
		PrincipalValidator: acceptEveryPrincipal{},
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	request := httptest.NewRequest(http.MethodGet, "/api/v2/anything", nil)
	request.Header.Set("X-API-Key", "a-key")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response, reached
}

func TestAnMCPTokenIsRefusedOnTheAPIKeyHeader(t *testing.T) {
	response, reached := apiKeyAs(t, auth.User{
		ID: "7", UserID: "7", TokenID: "9", AuthType: "token", CredentialKind: auth.CredentialKindMCP,
	})
	if reached {
		t.Fatal("an admin MCP token authenticated a request on X-API-Key")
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
	response, reached := apiKeyAs(t, auth.User{
		ID: "7", UserID: "7", TokenID: "9", AuthType: "token", CredentialKind: auth.CredentialKindToken,
	})
	if !reached || response.Code != http.StatusOK {
		t.Fatalf("a personal access token on X-API-Key: reached=%v status=%d", reached, response.Code)
	}
}
