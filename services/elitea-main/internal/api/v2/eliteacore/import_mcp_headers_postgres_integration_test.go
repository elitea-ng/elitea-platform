package eliteacore_test

// Issue #4088 over a REAL Postgres database and a REAL project vault: an
// imported MCP toolkit's typed header values are sealed into the destination
// project's vault on the import's own insert, as a toolkit save does, so an
// import never stores a header value in plain text. Skips like the other
// _postgres_integration_test.go files here.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

var importedHeaderReference = regexp.MustCompile(`^\{\{secret\.[0-9a-f]{32}\}\}$`)

func importMCPToolkit(t *testing.T, handler *eliteacore.Handler) map[string]any {
	t.Helper()
	encoded, _ := json.Marshal([]any{map[string]any{
		"entity": "toolkits", "name": "remote-mcp", "type": "mcp", "import_uuid": "tk-mcp",
		"settings": map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{
			"X-Tenant": "test-imported-header-value", "X-Ref": "Bearer {{secret.user_named}}", "X-Empty": "",
		}},
	}})
	request := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/elitea_core/import_wizard/prompt_lib/%s", projectOf(importProjectID)), bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: strconv.Itoa(importCallerID)}))
	recorder := httptest.NewRecorder()
	importRouter(handler).ServeHTTP(recorder, request)
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return body
}

func importedMCPRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), fmt.Sprintf(
		`SELECT settings::text FROM %s.elitea_tools WHERE type = 'mcp'`, tenantSchema(importProjectID)))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var settings []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		settings = append(settings, raw)
	}
	return settings
}

func TestImportSealsAnMCPToolkitsHeaderValues(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)
	t.Setenv(v2secrets.AllowUnwrappedEnvVar, "true")
	sealer, err := repos.NewCurrentSecretVaultRepository(pool, nil, repos.WithProjectVaultCreator(v2secrets.NewHandler(pool)))
	if err != nil {
		t.Fatal(err)
	}

	body := importMCPToolkit(t, eliteacore.NewHandler(pool, eliteacore.WithImportSecretSealer(sealer)))
	onlyImportedToolkitID(t, body)
	rows := importedMCPRows(t, pool)
	if len(rows) != 1 {
		t.Fatalf("imported %d MCP rows, want 1", len(rows))
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(rows[0]), &settings); err != nil {
		t.Fatal(err)
	}
	headers, _ := settings["headers"].(map[string]any)
	reference, _ := headers["X-Tenant"].(string)
	if !importedHeaderReference.MatchString(reference) {
		t.Fatalf("X-Tenant = %q, want a {{secret.NAME}} reference", reference)
	}
	if headers["X-Ref"] != "Bearer {{secret.user_named}}" || headers["X-Empty"] != "" {
		t.Fatalf("a reference or an empty header changed: %v", headers)
	}
	got, err := v2secrets.NewHandler(pool).ResolveSecretValue(ctx, projectOf(importProjectID).String(), reference)
	if err != nil || got != "test-imported-header-value" {
		t.Fatalf("the vault does not give back the imported value (%v)", err)
	}
}

// With no vault writer the toolkit is refused, never stored in plain text.
func TestImportRefusesAnMCPHeaderValueItCannotSeal(t *testing.T) {
	pool := newImportCorpusPool(t)
	provisionTenantProject(t, pool, importProjectID)
	body := importMCPToolkit(t, eliteacore.NewHandler(pool))
	if rows := importedMCPRows(t, pool); len(rows) != 0 {
		t.Fatalf("stored %d MCP rows with no vault to seal into", len(rows))
	}
	encoded, _ := json.Marshal(body)
	if bytes.Contains(encoded, []byte("test-imported-header-value")) {
		t.Fatal("the answer holds the header value")
	}
}
