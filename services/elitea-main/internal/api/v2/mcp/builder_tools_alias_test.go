package mcp

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func applicationsToolRouter(t *testing.T, permissions []string, executor internalApplicationExecutor) chi.Router {
	t.Helper()
	handler := NewHandler(nil, nil, nil, &recordingInternalPermissionResolver{
		resolution: auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41), Permissions: permissions},
	})
	handler.source = postgresToolSource{handler: handler}
	handler.internalApplications = executor
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Post("/app/{projectID}/mcp/*", handler.Endpoint)
	return router
}

func callApplicationsTool(t *testing.T, router chi.Router, name, arguments string) map[string]any {
	t.Helper()
	return resultOf(t, post(t, router, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/applications",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+arguments+`}}`))
}

func TestApplicationsCategoryServesTheV1BuilderReferenceUnderItsOwnName(t *testing.T) {
	router := applicationsToolRouter(t, []string{"models.applications.applications.list"}, nil)

	// topic is optional here, unlike get_pipeline_docs: no topic is the overview.
	result := callApplicationsTool(t, router, "get_elitea_core_builder_reference", `{}`)
	if result["isError"] == true {
		t.Fatalf("reference without topic failed: %v", result)
	}
	if text := textOf(t, result); !strings.Contains(text, "overview") {
		t.Fatalf("default topic is not the overview: %s", text)
	}

	// The same executor as the builder category: an unknown topic gets its list.
	result = callApplicationsTool(t, router, "get_elitea_core_builder_reference", `{"topic":"nope"}`)
	if result["isError"] != true || !strings.Contains(textOf(t, result), "available_topics") {
		t.Fatalf("unknown topic result = %v", result)
	}

	denied := applicationsToolRouter(t, []string{"models.applications.application.details"}, nil)
	if result := callApplicationsTool(t, denied, "get_elitea_core_builder_reference", `{}`); result["isError"] != true {
		t.Fatalf("reference without the list permission was served: %v", result)
	}
}

func TestApplicationsCategoryValidatesPipelineYAMLThroughTheBuilderExecutor(t *testing.T) {
	yaml := `{"yaml":"entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: ok\n"}`
	router := applicationsToolRouter(t, []string{"models.applications.application.details"}, nil)
	result := callApplicationsTool(t, router, "post_elitea_core_validate_pipeline", yaml)
	text := textOf(t, result)
	if result["isError"] == true || !strings.Contains(text, `"errors"`) || !strings.Contains(text, `"warnings"`) {
		t.Fatalf("validate result = %v", result)
	}

	denied := applicationsToolRouter(t, []string{"models.applications.applications.list"}, nil)
	if result := callApplicationsTool(t, denied, "post_elitea_core_validate_pipeline", yaml); result["isError"] != true {
		t.Fatalf("validate without the details permission ran: %v", result)
	}

	both := callApplicationsTool(t, router, "post_elitea_core_validate_pipeline", `{"yaml":"x: 1","draft_id":"`+strings.Repeat("a", 32)+`"}`)
	if both["isError"] != true {
		t.Fatalf("yaml and draft_id together were accepted: %v", both)
	}
}

func TestVersionUpdateWithToolsNeedsTheToolkitLinkPermissionToo(t *testing.T) {
	arguments := `{"application_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000004","tools":[{"toolkit_id":"00000000-0000-0000-0000-000000000009"}]}`

	executor := &recordingInternalApplicationExecutor{
		result: internalApplicationExecution{status: http.StatusCreated, body: []byte(`{}`)},
	}
	update := applicationsToolRouter(t, []string{"models.applications.version.update"}, executor)
	result := callApplicationsTool(t, update, "put_elitea_core_version", arguments)
	if result["isError"] != true || executor.calls != 0 || !strings.Contains(textOf(t, result), "models.applications.tool.patch") {
		t.Fatalf("update with tools but no link permission: calls=%d result=%v", executor.calls, result)
	}

	// Without tools the old permission is all that is needed.
	if result := callApplicationsTool(t, update, "put_elitea_core_version", `{"application_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000004","notes":"x"}`); result["isError"] == true || executor.calls != 1 {
		t.Fatalf("update without tools: calls=%d result=%v", executor.calls, result)
	}

	// An empty list links nothing and needs nothing more.
	if result := callApplicationsTool(t, update, "put_elitea_core_version", `{"application_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000004","notes":"x","tools":[]}`); result["isError"] == true || executor.calls != 2 {
		t.Fatalf("update with an empty tools list: calls=%d result=%v", executor.calls, result)
	}

	both := applicationsToolRouter(t, []string{"models.applications.version.update", "models.applications.tool.patch"}, executor)
	if result := callApplicationsTool(t, both, "put_elitea_core_version", arguments); result["isError"] == true || executor.calls != 3 {
		t.Fatalf("update with both permissions: calls=%d result=%v", executor.calls, result)
	}
}

func TestParseInternalToolLinks(t *testing.T) {
	links, problem := parseInternalToolLinks([]any{
		map[string]any{"toolkit_id": guidText(5), "selected_tools": []any{"a"}},
		map[string]any{"toolkit_id": guidText(6)},
		map[string]any{"toolkit_id": guidText(5), "selected_tools": []any{"b"}},
	})
	if problem != nil || len(links) != 2 || links[0].toolkitID != objectids.ToolkitIDFromTestNumber(5) || string(links[0].selected) != `["b"]` || links[1].selected != nil {
		t.Fatalf("links = %+v problem = %v", links, problem)
	}
	kept, _ := parseInternalToolLinks([]any{
		map[string]any{"toolkit_id": guidText(5), "selected_tools": []any{"a"}},
		map[string]any{"toolkit_id": guidText(5)},
	})
	if len(kept) != 1 || string(kept[0].selected) != `["a"]` {
		t.Fatalf("a later entry without selected_tools dropped the earlier selection: %+v", kept)
	}
	for name, bad := range map[string]any{
		"not a list":      "5",
		"bare id":         []any{float64(5)},
		"no id":           []any{map[string]any{}},
		"negative id":     []any{map[string]any{"toolkit_id": float64(-1)}},
		"unknown field":   []any{map[string]any{"toolkit_id": guidText(5), "type": "agent"}},
		"bad selection":   []any{map[string]any{"toolkit_id": guidText(5), "selected_tools": "a"}},
		"empty tool name": []any{map[string]any{"toolkit_id": guidText(5), "selected_tools": []any{""}}},
	} {
		if _, problem := parseInternalToolLinks(bad); problem == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestVersionUpdateRefusesAnAgentTypeThatCannotRunAndNamesTheAcceptedOnes(t *testing.T) {
	for _, kind := range []string{"react", "dial", "xml", "llama"} {
		_, problem := parseInternalVersionUpdate(map[string]any{"agent_type": kind}, internalVersionState{agentType: "openai"})
		if problem == nil {
			t.Fatalf("agent_type %q was accepted", kind)
		}
		text := string(problem.body)
		if !strings.Contains(text, kind) || !strings.Contains(text, "openai") || !strings.Contains(text, "pipeline") {
			t.Fatalf("refusal for %q does not name the accepted types: %s", kind, text)
		}
	}
	if _, problem := parseInternalVersionUpdate(map[string]any{"agent_type": "agent"}, internalVersionState{agentType: "pipeline"}); problem != nil {
		t.Fatalf("the runtime alias was refused: %s", problem.body)
	}
}
