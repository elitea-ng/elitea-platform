package mcp_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeContextChecker struct {
	verdict mcp.ContextLivenessVerdict
	err     error
	calls   atomic.Int32
}

func (f *fakeContextChecker) CheckContext(_ context.Context, _ mcp.InternalOBOClaims) (mcp.ContextLivenessVerdict, error) {
	f.calls.Add(1)
	return f.verdict, f.err
}

type fakePrincipalValidator struct {
	err error
}

func (f fakePrincipalValidator) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	if f.err != nil {
		return auth.User{}, f.err
	}
	return user, nil
}

type fakeTokenValidator struct{}

func (fakeTokenValidator) ValidateToken(_ context.Context, _ string) (auth.User, error) {
	return auth.User{}, errors.New("should never fall back to PAT validator for eio1.")
}

func newTestOBOKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestInternalOBOTokenMintVerifyAndConstraints(t *testing.T) {
	signer, err := mcp.NewInternalOBOSigner(newTestOBOKey(t))
	if err != nil {
		t.Fatal(err)
	}
	lease := time.Now().Add(10 * time.Minute)
	token, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "exec-ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		TargetProjects:    []objectids.ProjectID{objectids.ProjectIDFromTestNumber(8), objectids.ProjectIDFromTestNumber(9)},
		AllowedOperations: []string{mcp.OBOOpRead, mcp.OBOOpBuild},
		Epoch:             3,
		ExecutionLeaseExp: lease,
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if !strings.HasPrefix(token, mcp.InternalOBOTokenPrefix) {
		t.Fatalf("expected prefix eio1., got %q", token)
	}

	claims, err := signer.Verify(token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if claims.ActorUserID != objectids.UserIDFromTestNumber(41) || claims.ProjectID != objectids.ProjectIDFromTestNumber(7) || claims.Epoch != 3 || !claims.AllowsProject(objectids.ProjectIDFromTestNumber(8)) || claims.AllowsProject(objectids.ProjectIDFromTestNumber(99)) {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.ExpiresAt > lease.Unix()+1 {
		t.Fatalf("token expiry %d exceeded lease %d", claims.ExpiresAt, lease.Unix())
	}

	// Tampered signature must fail closed without echoing the token (flip a non-padding character in the 43-char base64url MAC).
	flipAt := len(token) - 4
	replacement := "A"
	if token[flipAt:flipAt+1] == "A" {
		replacement = "B"
	}
	tampered := token[:flipAt] + replacement + token[flipAt+1:]
	if _, err := signer.Verify(tampered); err == nil {
		t.Fatal("expected tampered token to fail")
	} else if strings.Contains(err.Error(), "eio1.") {
		t.Fatalf("error leaked token prefix: %v", err)
	}

	// TargetProjects > 16 must be rejected on mint.
	tooManyTargets := make([]objectids.ProjectID, mcp.MaxInternalOBOTargetProjects+1)
	for i := range tooManyTargets {
		tooManyTargets[i] = objectids.ProjectIDFromTestNumber(uint64(100 + i))
	}
	if _, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "exec-ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		TargetProjects:    tooManyTargets,
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             1,
		ExecutionLeaseExp: lease,
	}); err == nil {
		t.Fatal("expected >16 target_projects to fail")
	}

	// Expired lease rejected.
	if _, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "exec-ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             1,
		ExecutionLeaseExp: time.Now().Add(-time.Second),
	}); err == nil {
		t.Fatal("expected expired lease to fail")
	}
}

func TestInternalOBOEpochRevocationAndVerdictTTL(t *testing.T) {
	signer, err := mcp.NewInternalOBOSigner(newTestOBOKey(t))
	if err != nil {
		t.Fatal(err)
	}
	checker := &fakeContextChecker{
		verdict: mcp.ContextLivenessVerdict{
			Alive:          true,
			Epoch:          5,
			LeaseExpiresAt: time.Now().Add(5 * time.Minute),
		},
	}
	// Passing 30s must clamp strictly to <= MaxInternalOBOVerdictTTL (5s).
	cached := mcp.NewCachedContextChecker(checker, 30*time.Second)
	verifier, err := mcp.NewInternalOBOVerifier(signer, cached)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "ctx-rev-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             5,
		ExecutionLeaseExp: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	// First verify hits backing checker; immediate repeat hits cache (verdict TTL <= 5s).
	if _, err := verifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7)); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if _, err := verifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7)); err != nil {
		t.Fatalf("cached verify: %v", err)
	}
	if checker.calls.Load() != 1 {
		t.Fatalf("expected 1 backend call inside verdict TTL, got %d", checker.calls.Load())
	}

	// With short TTL <= 5s (50ms), bumping epoch revokes token immediately after TTL.
	shortCached := mcp.NewCachedContextChecker(checker, 40*time.Millisecond)
	shortVerifier, err := mcp.NewInternalOBOVerifier(signer, shortCached)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shortVerifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7)); err != nil {
		t.Fatalf("initial short verify: %v", err)
	}
	checker.verdict.Epoch = 6
	time.Sleep(60 * time.Millisecond)
	if _, err := shortVerifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7)); err == nil {
		t.Fatal("expected epoch bump to revoke token after verdict TTL")
	}

	// Revoked context (Alive=false) is NEVER cached even on immediate repeat.
	checker.verdict.Alive = false
	before := checker.calls.Load()
	_, _ = shortVerifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7))
	_, _ = shortVerifier.VerifyClaims(context.Background(), token, objectids.ProjectIDFromTestNumber(7))
	if checker.calls.Load() != before+2 {
		t.Fatalf("revoked verdict must not be cached: calls=%d before=%d", checker.calls.Load(), before)
	}
}

func TestInternalOBOEndpointAllowlistAndMaterialRefusal(t *testing.T) {
	claims := mcp.InternalOBOClaims{
		Version:           1,
		Ctx:               "ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead, mcp.OBOOpBuild, mcp.OBOOpCredentials, mcp.OBOOpRun},
		Epoch:             1,
	}

	// Any other secrets mutator is material and ALWAYS refused with
	// CREDENTIALS_VIA_FORM, even when all 4 ops are granted.
	if refusal := mcp.AuthorizeOBOOperation(claims, objectids.ProjectIDFromTestNumber(7), "secrets", mcp.Tool{Name: "delete_secrets_secret"}); refusal == nil ||
		refusal.Code != mcp.ErrCodeCredentialsViaForm {
		t.Fatalf("expected CREDENTIALS_VIA_FORM for an unlisted secrets mutator, got %+v", refusal)
	}
	// #3798: create and replace carry no material (they return the Secrets
	// settings link), so a credentials-scoped run token reaches them and a
	// token without the credentials scope does not.
	noCredentials := claims
	noCredentials.AllowedOperations = []string{mcp.OBOOpRead, mcp.OBOOpBuild, mcp.OBOOpRun}
	for _, secretTool := range []mcp.Tool{
		{Name: "post_secrets_secrets"},
		{Name: "put_secrets_secret"},
	} {
		if refusal := mcp.AuthorizeOBOOperation(claims, objectids.ProjectIDFromTestNumber(7), "secrets", secretTool); refusal != nil {
			t.Fatalf("expected %s allowed for a credentials-scoped token, got %+v", secretTool.Name, refusal)
		}
		if refusal := mcp.AuthorizeOBOOperation(noCredentials, objectids.ProjectIDFromTestNumber(7), "secrets", secretTool); refusal == nil ||
			refusal.Code != "OBO_OPERATION_SCOPE_DENIED" {
			t.Fatalf("expected scope refusal for %s without credentials, got %+v", secretTool.Name, refusal)
		}
	}

	if !mcp.IsMaterialEndpointPath(http.MethodPost, "/api/v2/secrets/secrets/7") ||
		!mcp.IsMaterialEndpointPath(http.MethodPut, "/api/v2/secrets/secret/7/TOKEN") ||
		!mcp.IsMaterialEndpointPath(http.MethodGet, "/api/v2/secrets/secret/7/raw") {
		t.Fatal("expected material_in/material_out paths to be flagged")
	}

	// Unknown tool fails closed.
	if refusal := mcp.AuthorizeOBOOperation(claims, objectids.ProjectIDFromTestNumber(7), "elitea_core/builder", mcp.Tool{Name: "unlisted_admin_tool"}); refusal == nil {
		t.Fatal("expected unknown tool to fail closed")
	}

	// Read-only token cannot invoke build tool.
	readOnly := claims
	readOnly.AllowedOperations = []string{mcp.OBOOpRead}
	if refusal := mcp.AuthorizeOBOOperation(readOnly, objectids.ProjectIDFromTestNumber(7), "elitea_core/builder", mcp.Tool{Name: "builder_propose"}); refusal == nil {
		t.Fatal("expected builder_propose refusal for read-only token")
	}
	if refusal := mcp.AuthorizeOBOOperation(readOnly, objectids.ProjectIDFromTestNumber(7), "elitea_core/builder", mcp.Tool{Name: "builder_find"}); refusal != nil {
		t.Fatalf("expected builder_find allowed for read-only token, got %+v", refusal)
	}
}

func TestInternalOBORouteIsolationInAuthMiddleware(t *testing.T) {
	signer, err := mcp.NewInternalOBOSigner(newTestOBOKey(t))
	if err != nil {
		t.Fatal(err)
	}
	checker := &fakeContextChecker{
		verdict: mcp.ContextLivenessVerdict{
			Alive:          true,
			Epoch:          2,
			LeaseExpiresAt: time.Now().Add(5 * time.Minute),
		},
	}
	verifier, err := mcp.NewInternalOBOVerifier(signer, checker)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "ctx-route",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             2,
		ExecutionLeaseExp: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	// Non-MCP route (InternalOBO nil) MUST reject eio1. with 403.
	r.Group(func(r chi.Router) {
		r.Use(apimw.Auth(apimw.AuthConfig{
			Validator:          fakeTokenValidator{},
			PrincipalValidator: fakePrincipalValidator{},
		}))
		r.Get("/api/v2/applications/{projectID}", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})
	// MCP route with InternalOBO admits valid eio1. for matching project 7 and rejects project 8.
	r.Group(func(r chi.Router) {
		r.Use(apimw.Auth(apimw.AuthConfig{
			Validator:          fakeTokenValidator{},
			PrincipalValidator: fakePrincipalValidator{},
			InternalOBO: &apimw.InternalOBOScope{
				Validator: verifier,
				Project:   func(req *http.Request) string { return chi.URLParam(req, "projectID") },
			},
		}))
		r.Post("/app/{projectID}/mcp/*", func(w http.ResponseWriter, r *http.Request) {
			claims, ok := mcp.InternalOBOClaimsFromContext(r.Context())
			if !ok || claims.ActorUserID != objectids.UserIDFromTestNumber(41) {
				http.Error(w, "missing obo claims", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
	})

	reqRest := httptest.NewRequest(http.MethodGet, "/api/v2/applications/7", nil)
	reqRest.Header.Set("Authorization", "Bearer "+token)
	recRest := httptest.NewRecorder()
	r.ServeHTTP(recRest, reqRest)
	if recRest.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on non-MCP route with eio1., got %d: %s", recRest.Code, recRest.Body.String())
	}

	reqMCPWrongProject := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000008/mcp/elitea_core/builder", nil)
	reqMCPWrongProject.Header.Set("Authorization", "Bearer "+token)
	recWrong := httptest.NewRecorder()
	r.ServeHTTP(recWrong, reqMCPWrongProject)
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong project with eio1., got %d: %s", recWrong.Code, recWrong.Body.String())
	}

	reqMCP := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", nil)
	reqMCP.Header.Set("Authorization", "Bearer "+token)
	recMCP := httptest.NewRecorder()
	r.ServeHTTP(recMCP, reqMCP)
	if recMCP.Code != http.StatusOK {
		t.Fatalf("expected 200 on MCP route with valid eio1., got %d: %s", recMCP.Code, recMCP.Body.String())
	}
}
