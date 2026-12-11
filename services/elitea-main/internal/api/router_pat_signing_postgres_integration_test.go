package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

// The /api/v2/auth/token route through NewRouter and a real database.
//
// The route signs nothing (issue 2961). A new token is v2 (elitea_pat_,
// only its hash stored), and a legacy row created before the upgrade is
// listed without being signed again: it shows no part of a bearer and
// carries format "legacy", which the clients show as a badge. Before, the
// list re-signed every legacy row with the deployment key, so a read of the
// token table plus that key gave a working credential.
//
// It runs against PostgreSQL because the route writes the row before it
// answers. ci-go.yml supplies ELITEA_TEST_DATABASE_URL.
func TestRouterTokenRouteSignsNothing(t *testing.T) {
	pool := newPATSigningPool(t)
	const sessionSecret = "changeme-standalone"

	legacyUUID := "6b1c6f2e-3a4d-4e5f-8a9b-0c1d2e3f4a5b"
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__token (uuid, user_id, name) VALUES ($1, 1, 'legacy-token')`, legacyUUID); err != nil {
		t.Fatalf("seed a legacy token: %v", err)
	}
	// A purpose token the runtime minted: never listed to its owner.
	runToken, err := authsvc.NewPurposeTokenMinter(pool).MintActorToken(context.Background(), 1)
	if err != nil {
		t.Fatalf("mint a run token: %v", err)
	}

	router := NewRouter(RouterConfig{
		Pool:               pool,
		AuthValidator:      apimw.TokenValidator(testTokenValidator{user: authenticatedTestUser()}),
		PrincipalValidator: testPrincipalValidator{},
		SessionSecret:      sessionSecret,
	})

	token := createPATThroughRouter(t, router, sessionSecret, "router-token")
	if !authsvc.IsPATv2(token) || patTokenVerifies(t, token, []byte(sessionSecret)) {
		t.Fatalf("the route returned %q, want an unsigned elitea_pat_ token", truncatedToken(token))
	}
	if _, err := authsvc.NewLocalValidator(pool, sessionSecret).ValidateToken(context.Background(), token); err != nil {
		t.Fatalf("the created v2 token does not validate: %v", err)
	}

	listed := listPATsThroughRouter(t, router, sessionSecret)
	legacy, ok := listed[legacyUUID]
	if !ok || legacy.Token != "…" || legacy.Format != "legacy" {
		t.Fatalf("listed legacy token = %+v (found %t), want the bare display and format legacy", legacy, ok)
	}
	rebuilt, err := authsvc.SignBaselinePAT([]byte(sessionSecret), &legacyUUID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Token != "…" || len(rebuilt) < 7 || legacy.Token == "..."+rebuilt[len(rebuilt)-7:] {
		t.Fatal("the list signed the legacy row again")
	}
	formats := map[string]int{}
	for _, entry := range listed {
		formats[entry.Format]++
	}
	if len(listed) != 2 || formats["v2"] != 1 || formats["legacy"] != 1 {
		t.Fatalf("listed = %+v, want the created v2 token and the legacy one, and no run token", listed)
	}
	if strings.Contains(fmt.Sprint(listed), runToken) {
		t.Fatal("the list shows the run token")
	}

	// Issue 2559 through the real Auth middleware: the provenance the handler
	// reads is the one serveAuthenticated records, not a test context.
	t.Run("a bearer token cannot mint a token", func(t *testing.T) {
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
}

// truncatedToken keeps a failure message free of a usable bearer.
func truncatedToken(token string) string {
	if len(token) > 14 {
		return token[:14] + "…"
	}
	return token
}

// listedPAT is one entry of the token list.
type listedPAT struct {
	Token  string `json:"token"`
	Format string `json:"format"`
}

// listPATsThroughRouter answers GET /api/v2/auth/token/ for user 1's browser
// session, as a map from token uuid to the listed entry.
func listPATsThroughRouter(t *testing.T, router http.Handler, sessionSecret string) map[string]listedPAT {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/auth/token/", nil)
	request.AddCookie(&http.Cookie{Name: "elitea_session", Value: sessionToken(sessionSecret, "1")})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/auth/token/ = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var listed []struct {
		UUID *string `json:"uuid"`
		listedPAT
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode the token list: %v", err)
	}
	values := make(map[string]listedPAT, len(listed))
	for _, entry := range listed {
		if entry.UUID != nil {
			values[*entry.UUID] = entry.listedPAT
		}
	}
	return values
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
	// query reads secret_hash (issue 2960), which shared 0369 adds, and
	// purpose (issue 2961), which shared 0375 adds. The validator and the
	// token list join the project binding of shared 0071.
	for _, name := range []string{
		"shared/0071_token_project_binding.sql", "shared/0125_token_lifecycle.sql",
		"shared/0265_token_admin_access.sql", "shared/0369_pat_secret_hash.sql",
		"shared/0375_pat_purpose.sql",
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
