package api

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The seam between RouterConfig.PATSigner and the /api/v2/auth/token route.
//
// THE DEFECT. The route signed every personal access token with
// APPLICATION_SECRET_KEY. A deployment with an authentication configuration
// file reads a token back with a DIFFERENT key: the bytes of
// credentials.pat_signing_key_file. Every token that deployment issued failed
// on first use, and the route shows the plaintext one time only.
//
// WHY THIS TEST EXISTS BESIDE THE HANDLER TEST.
// internal/api/v2/auth/tokens_signing_test.go proves the HANDLER prefers the
// signer, and cmd/elitea-main proves the composition root BUILDS one. Neither
// touches the line that joins them: NewRouter reads cfg.PATSigner and turns it
// into v2auth.WithTokenSigner. That line is where the defect lived. A refactor
// that drops it leaves both other suites green.
//
// It runs against PostgreSQL because the route signs a token only after it
// writes the row. ci-go.yml supplies ELITEA_TEST_DATABASE_URL.
func TestRouterSignsPersonalAccessTokensWithTheConfiguredKey(t *testing.T) {
	pool := newPATSigningPool(t)

	patKey := []byte("0123456789abcdef0123456789abcdef")
	const sessionSecret = "changeme-standalone"

	// The route issues the v2 format (issue 2960), which has no signature.
	// The signer still makes the bearer of every legacy row (created before
	// the upgrade, or by an internal issuer until issue 2961). The token list
	// shows that bearer masked to its last 7 characters, so the list is where
	// the seam stays visible.
	legacyUUID := "6b1c6f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b"
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__token (uuid, user_id, name) VALUES ($1, 1, 'legacy-token')`, legacyUUID); err != nil {
		t.Fatalf("seed a legacy token: %v", err)
	}

	t.Run("a configured signer signs the token", func(t *testing.T) {
		signer := &routerPATSignerStub{key: patKey}
		router := NewRouter(RouterConfig{
			Pool:               pool,
			AuthValidator:      apimw.TokenValidator(testTokenValidator{user: authenticatedTestUser()}),
			PrincipalValidator: testPrincipalValidator{},
			SessionSecret:      sessionSecret,
			PATSigner:          signer,
		})

		token := createPATThroughRouter(t, router, sessionSecret, "router-signer-token")
		if !authsvc.IsPATv2(token) || patTokenVerifies(t, token, patKey) || patTokenVerifies(t, token, []byte(sessionSecret)) {
			t.Fatalf("the route returned %q, want an unsigned elitea_pat_ token", truncatedToken(token))
		}
		if signer.calls != 0 {
			t.Fatalf("deployment signer calls = %d for a v2 create, want 0", signer.calls)
		}
		// The real validator reads the created token back from the row.
		if _, err := authsvc.NewLocalValidator(pool, sessionSecret).ValidateToken(context.Background(), token); err != nil {
			t.Fatalf("the created v2 token does not validate: %v", err)
		}

		listed := listPATsThroughRouter(t, router, sessionSecret)[legacyUUID]
		expected, err := (&routerPATSignerStub{key: patKey}).SignPAT(&legacyUUID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if signer.calls == 0 || listed != "..."+expected[len(expected)-7:] {
			t.Fatalf("deployment signer calls = %d, listed legacy token %q: NewRouter did not pass "+
				"cfg.PATSigner to the auth handler, so the route signed with "+
				"APPLICATION_SECRET_KEY and no validator can read the token back", signer.calls, listed)
		}
	})

	// Issue 2559 through the real Auth middleware: the provenance the handler
	// reads is the one serveAuthenticated records, not a test context.
	t.Run("a bearer token cannot mint a token", func(t *testing.T) {
		router := NewRouter(RouterConfig{
			Pool:               pool,
			AuthValidator:      apimw.TokenValidator(testTokenValidator{user: authenticatedTestUser()}),
			PrincipalValidator: testPrincipalValidator{},
			SessionSecret:      sessionSecret,
		})
		request := httptest.NewRequest(http.MethodPost, "/api/v2/auth/token/",
			bytes.NewReader([]byte(`{"name":"minted-by-a-token"}`)))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(request))
		var refusal struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
		if recorder.Code != http.StatusForbidden || refusal.Error.Code != "token_mint_browser_session_required" {
			t.Fatalf("POST /api/v2/auth/token/ with a bearer = %d %s, want 403 token_mint_browser_session_required",
				recorder.Code, recorder.Body.String())
		}
	})

	t.Run("no signer falls back to the session secret", func(t *testing.T) {
		router := NewRouter(RouterConfig{
			Pool:               pool,
			AuthValidator:      apimw.TokenValidator(testTokenValidator{user: authenticatedTestUser()}),
			PrincipalValidator: testPrincipalValidator{},
			SessionSecret:      sessionSecret,
		})

		token := createPATThroughRouter(t, router, sessionSecret, "router-fallback-token")
		if !authsvc.IsPATv2(token) {
			t.Fatalf("the route returned %q, want an elitea_pat_ token", truncatedToken(token))
		}

		// The OIDC-only shape. APPLICATION_SECRET_KEY both signs a legacy
		// bearer and reads it back, so the fallback must stay.
		listed := listPATsThroughRouter(t, router, sessionSecret)[legacyUUID]
		expected, err := authsvc.SignBaselinePAT([]byte(sessionSecret), &legacyUUID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if listed != "..."+expected[len(expected)-7:] {
			t.Fatalf("listed legacy token %q is not signed with APPLICATION_SECRET_KEY, "+
				"which the OIDC-only validator reads it back with", listed)
		}
	})
}

// truncatedToken keeps a failure message free of a usable bearer.
func truncatedToken(token string) string {
	if len(token) > 14 {
		return token[:14] + "…"
	}
	return token
}

// listPATsThroughRouter answers GET /api/v2/auth/token/ for user 1's browser
// session, as a map from token uuid to the listed token value.
func listPATsThroughRouter(t *testing.T, router http.Handler, sessionSecret string) map[string]string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/auth/token/", nil)
	request.AddCookie(&http.Cookie{Name: "elitea_session", Value: sessionToken(sessionSecret, "1")})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/auth/token/ = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var listed []struct {
		UUID  *string `json:"uuid"`
		Token string  `json:"token"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode the token list: %v", err)
	}
	values := make(map[string]string, len(listed))
	for _, entry := range listed {
		if entry.UUID != nil {
			values[*entry.UUID] = entry.Token
		}
	}
	return values
}

// routerPATSignerStub stands in for the deployment's authentication graph. It
// holds the key that graph validates a token with.
type routerPATSignerStub struct {
	key   []byte
	calls int
}

func (s *routerPATSignerStub) SignPAT(tokenUUID *string, expiresAt *time.Time) (string, error) {
	s.calls++
	var expires *string
	if expiresAt != nil {
		value := expiresAt.Format("2006-01-02T15:04")
		expires = &value
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.MapClaims{
		"uuid":    tokenUUID,
		"expires": expires,
	}).SignedString(s.key)
}

// createPATThroughRouter mints through a BROWSER session (a signed
// `elitea_session` cookie for user 1): a bearer token may not mint a personal
// access token (issue 2559, v2/auth/token_mint_policy.go).
func createPATThroughRouter(t *testing.T, router http.Handler, sessionSecret, name string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		t.Fatalf("encode the request body: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/auth/token/", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: "elitea_session", Value: sessionToken(sessionSecret, "1")})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /api/v2/auth/token/ = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	if created.Token == "" {
		t.Fatalf("the route returned no token: %s", recorder.Body.String())
	}
	return created.Token
}

func patTokenVerifies(t *testing.T, token string, key []byte) bool {
	t.Helper()
	_, err := jwt.Parse(token,
		func(*jwt.Token) (any, error) { return key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS512.Alg()}),
	)
	return err == nil
}

// newPATSigningPool builds a throwaway database that holds the two tables the
// token route writes. The route signs a token only after the INSERT commits,
// so a stub repository cannot reach the signing seam.
func newPATSigningPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL")) == "" {
		t.Skipf("set ELITEA_TEST_DATABASE_URL to run the personal access token signing seam test")
	}
	pool := newStatusOKIntegrationPool(t)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	source := filepath.Join("..", "infra", "db", "migrations", "001_initial.sql")
	initial, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	if _, err := pool.Exec(ctx, string(initial)); err != nil {
		t.Fatalf("apply %s: %v", source, err)
	}
	// The create transaction also stamps elitea_identity.token_lifecycle
	// (tokens.go Create → repos.RecordPATIssued), so the schema this pool holds
	// has to include the migration that creates it or every POST is a 500.
	// CreatePATForActiveUser returns auth_core__token.admin_access and
	// admin_scopes (ADR-0059 R1.1), which shared 0265 adds, and every PAT
	// query reads secret_hash (issue 2960), which shared 0369 adds. The
	// validator and the token list join the project binding of shared 0071.
	for _, name := range []string{
		"shared/0071_token_project_binding.sql", "shared/0125_token_lifecycle.sql",
		"shared/0265_token_admin_access.sql", "shared/0369_pat_secret_hash.sql",
	} {
		body, err := platformmigrations.Files.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	// The token owner. authenticatedTestUser presents user 1.
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (id, email, name)
VALUES (1, 'member@test.local', 'Member')
ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("seed the token owner: %v", err)
	}
	// The naive-clock probe the dbtest template installs, after the last
	// schema statement: a writer that stores the session-local clock in a
	// `timestamp` WITHOUT time zone column fails instead of passing unread.
	if err := dbtest.InstallNaiveClockProbe(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
