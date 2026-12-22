package toolkits

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// The edit form over a stored row: read, save unchanged, change the address,
// and load the tools with what the form shows.
func TestToolkitFormKeepsTheStoredValuesOfItsAddress(t *testing.T) {
	pool := newToolkitsIntegrationPool(t)
	if err := db.RunMigrations(t.Context(), pool); err != nil {
		t.Fatalf("run baseline migrations: %v", err)
	}
	const stored = "postgres://user:value-a@db.example.test/one"
	var databaseID, serverID int64
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO p_1.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
		VALUES ('db', 'database', '', jsonb_build_object('connection_string', $1::text), '{}', 1, 7, now() AT TIME ZONE 'UTC')
		RETURNING id`, stored).Scan(&databaseID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO p_1.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
		VALUES ('server', 'mcp', '', '{"url": "https://mcp.example.test/mcp", "headers": {"X-A": "value-a"}}', '{}', 1, 7, now() AT TIME ZONE 'UTC')
		RETURNING id`).Scan(&serverID); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(pool)
	router := chi.NewRouter()
	router.Get("/tools/{projectID}", handler.List)
	router.Get("/tool/{projectID}/{toolkitID}", handler.Get)
	router.Put("/tool/{projectID}/{toolkitID}", handler.Update)
	send := func(method, path, body string, want int) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
		if recorder.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, recorder.Code, want, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "value-a") {
			t.Fatalf("%s %s serves a stored value: %s", method, path, recorder.Body.String())
		}
		return recorder.Body.String()
	}
	databasePath := "/tool/1/" + strconv.FormatInt(databaseID, 10)
	for _, path := range []string{"/tools/1", databasePath, "/tool/1/" + strconv.FormatInt(serverID, 10)} {
		if body := send(http.MethodGet, path, "", http.StatusOK); !strings.Contains(body, toolkitexport.Withheld) {
			t.Errorf("%s does not mark the value: %s", path, body)
		}
	}
	send(http.MethodPut, databasePath, `{"name": "renamed", "settings": {"connection_string": "`+toolkitexport.Withheld+`"}}`, http.StatusOK)
	var held string
	if err := pool.QueryRow(t.Context(), `SELECT settings->>'connection_string' FROM p_1.elitea_tools WHERE id = $1`, databaseID).Scan(&held); err != nil || held != stored {
		t.Fatalf("the save stored %q, %v", held, err)
	}
	refused := send(http.MethodPut, databasePath, `{"settings": {"connection_string": "`+toolkitexport.Withheld+`", "host": "other.example.test"}}`, http.StatusBadRequest)
	if !strings.Contains(refused, savedvalue.ReentryCode) {
		t.Errorf("the refusal has no %s: %s", savedvalue.ReentryCode, refused)
	}

	marked := map[string]string{"X-A": toolkitexport.Withheld}
	address, headers, found, err := handler.ResolveMCPConnection(t.Context(), 1, "mcp", "https://mcp.example.test/mcp", marked)
	if err != nil || !found || address != "https://mcp.example.test/mcp" || headers["X-A"] != "value-a" {
		t.Fatalf("resolve = %s %v %v %v", address, headers, found, err)
	}
	if _, _, found, _ := handler.ResolveMCPConnection(t.Context(), 1, "mcp", "https://other.example.test/mcp", marked); found {
		t.Fatal("a stored value was resolved for another address")
	}
}
