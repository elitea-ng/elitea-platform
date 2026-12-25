package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2artifacts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// #4015 (ADR-0039 A1.6): a governed run's token reads the toolkit row and the
// type catalogue only on the handler the router binds for the provider
// bridge, and only in its own project. The public routes of the same paths
// keep refusing it, as every route group without the provider-tools scope
// does.
func TestTheProviderToolsAudienceIsAcceptedOnlyOnTheBridgesToolkitReads(t *testing.T) {
	signer, err := runtoken.NewSigner(runtoken.DeriveKey([]byte("pat-signing-key")))
	if err != nil {
		t.Fatal(err)
	}
	token, err := signer.Issue(runtoken.Binding{
		ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1",
		FenceToken: bytes.Repeat([]byte{1}, 32), ProjectID: testProject1, UserID: objectids.UserIDFromTestNumber(1), TokenID: objectids.TokenIDFromTestNumber(11),
	})
	if err != nil {
		t.Fatal(err)
	}
	live := true
	validator, err := runtoken.NewValidator(signer, switchableLeases{live: &live})
	if err != nil {
		t.Fatal(err)
	}
	governed := NewGovernedProviderToolkits()
	router := NewRouter(RouterConfig{
		AuthValidator:              testTokenValidator{user: authenticatedTestUser()},
		PrincipalValidator:         testPrincipalValidator{},
		AppsRepo:                   struct{ applications.Repository }{},
		ArtifactHandler:            v2artifacts.NewHandler(alwaysSucceedsArtifactRepo{}, alwaysSucceedsArtifactStore{}),
		ArtifactPermissionResolver: fakePermissionResolver{granted: allArtifactPermissions},
		ProjectPermissionResolver: fakePermissionResolver{granted: []string{
			"models.applications.tool.details", "models.applications.toolkits.details",
		}},
		RunTokens:                validator,
		GovernedProviderToolkits: governed,
	})
	serve := func(handler http.Handler, path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, path := range []string{
		"/api/v2/elitea_core/tool/prompt_lib/00000000-0000-0000-0000-000000000001/41",
		"/api/v2/elitea_core/toolkits/prompt_lib/00000000-0000-0000-0000-000000000001",
	} {
		// The public route refuses the token: no group but the bridge's names
		// the provider-tools audience.
		if response := serve(router, path); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "run_token_audience") {
			t.Errorf("public %s: %d %s, want 403 run_token_audience", path, response.Code, response.Body)
		}
		// The bridge's handler admits it in its own project: the request
		// reaches the toolkit handler past authentication and RBAC (with no
		// database here the row read panics; the catalogue answers).
		if !reachesHandler(func() bool {
			code := serve(governed, path).Code
			return code != http.StatusUnauthorized && code != http.StatusForbidden
		}) {
			t.Errorf("governed %s: the token was not admitted", path)
		}
		// And never in another project.
		other := strings.Replace(path, "prompt_lib/00000000-0000-0000-0000-000000000001", "prompt_lib/00000000-0000-0000-0000-000000000002", 1)
		if response := serve(governed, other); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "run_token_scope") {
			t.Errorf("governed %s: %d %s, want 403 run_token_scope", other, response.Code, response.Body)
		}
	}
	// A path the bridge's handler does not serve is not found there.
	if response := serve(governed, "/api/v2/elitea_core/tools/prompt_lib/00000000-0000-0000-0000-000000000001"); response.Code != http.StatusNotFound &&
		response.Code != http.StatusMethodNotAllowed {
		t.Errorf("an unlisted route answered %d on the governed handler", response.Code)
	}
}

// reachesHandler reports whether serving got past authentication and RBAC
// into the toolkit handler: it answered other than 401/403, or it panicked
// on the nil pool of this test.
func reachesHandler(serve func() bool) (reached bool) {
	defer func() {
		if recover() != nil {
			reached = true
		}
	}()
	return serve()
}
