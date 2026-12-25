package eliteacore_test

// Issue #4088 over a REAL Postgres database: Load Tools resolves a sealed
// header secret only for the server URL an MCP toolkit of the project
// already sends it to, so a value saved for one server is never sent to
// another URL the caller types.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

type boundHeaderSecrets struct{ asked int }

func (b *boundHeaderSecrets) ReadMCPHeaderSecret(_ context.Context, _ objectids.ProjectID, name string) (string, bool, error) {
	b.asked++
	return "Bearer test-bound-token", name == "0123456789abcdef0123456789abcdef", nil
}

func TestMCPSyncToolsSendsASealedSecretOnlyToItsOwnServer(t *testing.T) {
	pool := newImportCorpusPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisionTenantProject(t, pool, importProjectID)

	var seen []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	saved := server.URL + "/mcp"
	const reference = "{{secret.0123456789abcdef0123456789abcdef}}"
	settings, _ := json.Marshal(map[string]any{"url": saved, "headers": map[string]any{"Authorization": reference}})
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
		VALUES ('remote', 'mcp', $1::jsonb, $2, $3, '', '{}'::jsonb, now() AT TIME ZONE 'UTC')`, tenantSchema(importProjectID)),
		string(settings), projectOf(importProjectID), importCallerID); err != nil {
		t.Fatal(err)
	}

	load := func(url string) string {
		encoded, _ := json.Marshal(map[string]any{"url": url, "headers": map[string]string{"Authorization": reference}})
		request := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/mcp_sync_tools/prompt_lib/%s", projectOf(importProjectID)), strings.NewReader(string(encoded)))
		route := chi.NewRouteContext()
		route.URLParams.Add("projectID", projectOf(importProjectID).String())
		request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, route))
		recorder := httptest.NewRecorder()
		eliteacore.NewHandler(pool, eliteacore.WithHTTPClient(server.Client()),
			eliteacore.WithMCPHeaderSecrets(&boundHeaderSecrets{})).MCPSyncTools(recorder, request)
		return recorder.Body.String()
	}

	// Its own server: the secret is sent (the server then refuses it, which
	// is not what this measures).
	load(saved)
	if len(seen) == 0 || seen[0] != "Bearer test-bound-token" {
		t.Fatalf("the bound secret was not sent to its own server: %v", seen)
	}
	// Another URL on the same host: refused, nothing sent.
	seen = nil
	if answer := load(server.URL + "/other"); !strings.Contains(answer, "another server URL") || len(seen) != 0 {
		t.Fatalf("a sealed secret went to another URL: answer=%s sent=%d", answer, len(seen))
	}
}
