package eliteacore_test

// Issue #4510 — an agent file with a toolkit type this deployment does not
// describe imported without a message and created the toolkit, while the
// toolkits API refuses the same type 400. The import now asks the toolkits
// handler's own rule. Every case reads the ROW back, not only the answer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type dynamicTypes struct {
	types map[string]map[string]any
	err   error
}

func (s dynamicTypes) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return s.types, s.err
}

// importAs posts the entities through handler and returns the answer.
func importAs(t *testing.T, handler *eliteacore.Handler, entities []any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(entities)
	if err != nil {
		t.Fatalf("marshal import body: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/elitea_core/import_wizard/prompt_lib/%s", projectOf(importProjectID)), bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: fmt.Sprintf("%s", importCallerID)}))
	recorder := httptest.NewRecorder()
	importRouter(handler).ServeHTTP(recorder, request)
	// A partial import answers 207 and one that imported nothing answers 400, each with the same body.
	if recorder.Code != http.StatusOK && recorder.Code != http.StatusCreated && recorder.Code != http.StatusMultiStatus && recorder.Code != http.StatusBadRequest {
		t.Fatalf("import status = %d - body %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return body
}

func toolkitRows(t *testing.T, pool *pgxpool.Pool, name string) int {
	t.Helper()
	var rows int
	query := fmt.Sprintf(`SELECT count(*) FROM %s.elitea_tools WHERE name = $1`, tenantSchema(importProjectID))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := pool.QueryRow(ctx, query, name).Scan(&rows); err != nil {
		t.Fatalf("count toolkit rows: %v", err)
	}
	return rows
}

func toolkitEntry(name, toolkitType string) map[string]any {
	entry := map[string]any{"entity": "toolkits", "name": name, "import_uuid": "uuid-" + name, "settings": map[string]any{}}
	if toolkitType != "" {
		entry["type"] = toolkitType
	}
	return entry
}

func errorsOf(body map[string]any, channel string) []any {
	errs, _ := body["errors"].(map[string]any)
	list, _ := errs[channel].([]any)
	return list
}

func TestToolkitImportJudgesTheTypeAsASaveDoes(t *testing.T) {
	pool := newImportCorpusPool(t)
	provisionTenantProject(t, pool, importProjectID)
	dynamic := dynamicTypes{types: map[string]map[string]any{"mcp_docs": {"properties": map[string]any{}}}}
	wired := eliteacore.NewHandler(pool, eliteacore.WithToolkitTypeChecker(toolkits.NewHandlerWithRepo(nil, toolkits.WithDynamicTypeSchemas(dynamic))))

	t.Run("an unknown type is refused by name and the agent still imports", func(t *testing.T) {
		body := importAs(t, wired, []any{
			map[string]any{
				"name": "agent-with-bad-toolkit", "import_uuid": "app-1",
				"versions": []any{map[string]any{
					"name": "latest", "agent_type": "openai", "instructions": "x", "import_version_uuid": "ver-1",
					"tools": []any{map[string]any{"import_uuid": "uuid-bad-type", "selected_tools": map[string]any{}}},
				}},
			},
			toolkitEntry("bad-type", "no_such_type"),
		})
		entries := errorsOf(body, "toolkits")
		if len(entries) != 1 {
			t.Fatalf("errors.toolkits = %v, want one entry", entries)
		}
		entry, _ := entries[0].(map[string]any)
		msg, _ := entry["msg"].(string)
		if entry["name"] != "bad-type" || entry["type"] != "no_such_type" || !strings.Contains(msg, "unknown toolkit type") || !strings.Contains(msg, "no_such_type") {
			t.Errorf("entry = %v, want the toolkit's name and type in an unknown-type message", entry)
		}
		if rows := toolkitRows(t, pool, "bad-type"); rows != 0 {
			t.Errorf("the refused toolkit has %d rows, want none", rows)
		}
		// The agent row is written without the toolkit; its missing link is
		// reported the way any failed toolkit's link already was.
		var agentRows int
		query := fmt.Sprintf(`SELECT count(*) FROM %s.applications WHERE name = 'agent-with-bad-toolkit'`, tenantSchema(importProjectID))
		if err := pool.QueryRow(context.Background(), query).Scan(&agentRows); err != nil || agentRows != 1 {
			t.Errorf("agent rows = %d (%v), want the agent imported without the toolkit", agentRows, err)
		}
	})

	for _, accepted := range []struct{ name, toolkitType string }{
		{"known built-in", "github"},
		{"dynamic catalogue", "mcp_docs"},
		{"custom default", ""},
		{"custom", "custom"},
	} {
		t.Run(accepted.name+" is imported", func(t *testing.T) {
			name := "ok-" + strings.ReplaceAll(accepted.name, " ", "-")
			body := importAs(t, wired, []any{toolkitEntry(name, accepted.toolkitType)})
			if refusals := errorsOf(body, "toolkits"); len(refusals) != 0 {
				t.Fatalf("errors.toolkits = %v, want none", refusals)
			}
			if rows := toolkitRows(t, pool, name); rows != 1 {
				t.Errorf("toolkit rows = %d, want 1", rows)
			}
		})
	}

	t.Run("an application toolkit is not refused as an unknown type", func(t *testing.T) {
		body := importAs(t, wired, []any{toolkitEntry("sub-agent", "application")})
		for _, raw := range errorsOf(body, "toolkits") {
			entry, _ := raw.(map[string]any)
			if msg, _ := entry["msg"].(string); strings.Contains(msg, "unknown toolkit type") || strings.Contains(msg, "cannot be checked") {
				t.Errorf("an application toolkit was refused as a type: %v", entry)
			}
		}
	})

	t.Run("an unreadable type source fails the toolkit with its own message", func(t *testing.T) {
		down := eliteacore.NewHandler(pool, eliteacore.WithToolkitTypeChecker(
			toolkits.NewHandlerWithRepo(nil, toolkits.WithDynamicTypeSchemas(dynamicTypes{err: errors.New("down")}))))
		body := importAs(t, down, []any{toolkitEntry("unjudged", "no_such_type")})
		entries := errorsOf(body, "toolkits")
		if len(entries) != 1 {
			t.Fatalf("errors.toolkits = %v, want one entry", entries)
		}
		entry, _ := entries[0].(map[string]any)
		msg, _ := entry["msg"].(string)
		if strings.Contains(msg, "unknown") || !strings.Contains(msg, "cannot be checked") || entry["name"] != "unjudged" {
			t.Errorf("entry = %v, want an honest message that does not call the type unknown", entry)
		}
		if rows := toolkitRows(t, pool, "unjudged"); rows != 0 {
			t.Errorf("rows = %d, want none: a type that could not be judged is not stored", rows)
		}
	})

	t.Run("an unwired handler still checks, against the built-in types", func(t *testing.T) {
		bare := eliteacore.NewHandler(pool)
		if bare.ToolkitTypeCheckerWired() {
			t.Fatal("a bare handler reports a wired checker")
		}
		body := importAs(t, bare, []any{toolkitEntry("bare-bad", "no_such_type")})
		if len(errorsOf(body, "toolkits")) != 1 || toolkitRows(t, pool, "bare-bad") != 0 {
			t.Errorf("an unwired handler skipped the check: %v", body)
		}
	})
}
