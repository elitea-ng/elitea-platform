package eliteacore_test

// Issue 4245, against the real schema: the version validator no longer answers
// valid for a pipeline the Worker refuses at the start of a run. It names the
// node, the field and the reason, from the rules a run applies. The base
// pipeline of the issue and an agent stay valid.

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

func pipelineDefinition(state, mapping, input, output string) string {
	return fmt.Sprintf(`state:
  text: {type: str, value: hello}
  out: {type: str}
%sentry_point: echo
nodes:
- id: echo
  type: llm
  input: [%s]
  input_mapping:
    system: {type: fixed, value: Repeat the text.}
    task: {type: fstring, value: "Text: {text}"}
    chat_history: {type: fixed, value: []}
%s  output: [%s]
  transition: END
`, state, input, mapping, output)
}

func TestVersionValidatorReportsThePipelineTheWorkerRefuses(t *testing.T) {
	pool := newPublishCopyPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var appID objectids.ApplicationID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at) VALUES ('validator pipeline', 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`).Scan(&appID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	seed := func(name, agentType, instructions string) objectids.ApplicationVersionID {
		t.Helper()
		var versionID objectids.ApplicationVersionID
		if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, status, author_id, instructions, agent_type, created_at)
VALUES ($1, $2, 'draft', '00000000-0000-0000-0000-000000000001', $3, $4, now() AT TIME ZONE 'UTC') RETURNING id`, appID, name, instructions, agentType).Scan(&versionID); err != nil {
			t.Fatalf("seed version %s: %v", name, err)
		}
		return versionID
	}
	handler := eliteacore.NewHandler(pool)
	router := chi.NewRouter()
	router.Get("/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}", handler.VersionValidator)
	validate := func(versionID objectids.ApplicationVersionID) (bool, []map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
			fmt.Sprintf("/version_validator/prompt_lib/00000000-0000-0000-0000-000000000001/%s/%s", appID, versionID), nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
		}
		var body struct {
			Valid            bool             `json:"valid"`
			DefinitionErrors []map[string]any `json:"definition_errors"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		if body.DefinitionErrors == nil {
			t.Fatalf("definition_errors is null, want a list: %s", recorder.Body.String())
		}
		return body.Valid, body.DefinitionErrors
	}

	if valid, errs := validate(seed("base", "pipeline", pipelineDefinition("", "", "text", "out"))); !valid || len(errs) != 0 {
		t.Fatalf("the base pipeline of the issue: valid = %v, errors = %v", valid, errs)
	}
	if valid, errs := validate(seed("an agent", "agent", "help the user")); !valid || len(errs) != 0 {
		t.Fatalf("an agent: valid = %v, errors = %v", valid, errs)
	}

	for name, tc := range map[string]struct {
		instructions        string
		node, field, reason string
	}{
		"A a state default of the wrong type": {pipelineDefinition("  extra: {type: dict, value: ''}\n", "", "text", "out"), "", "extra", "the default value is not of the type dict"},
		"B a mapping field the node lacks":    {pipelineDefinition("", "    page_title: {type: fixed, value: null}\n", "text", "out"), "echo", "input_mapping.page_title", `an LLM node has no input mapping field "page_title"`},
		"C an input the state does not have":  {pipelineDefinition("", "", "text, not_declared", "out"), "echo", "input", `the input "not_declared" is not declared in the pipeline state`},
		"D an output the state does not have": {pipelineDefinition("", "", "text", "out, not_declared_out"), "echo", "output", `the output "not_declared_out" is not declared in the pipeline state`},
	} {
		t.Run(name, func(t *testing.T) {
			valid, errs := validate(seed(name, "pipeline", tc.instructions))
			if valid || len(errs) != 1 {
				t.Fatalf("valid = %v, errors = %v: a pipeline the Worker refuses is not valid and is named once", valid, errs)
			}
			entry := errs[0]
			gotNode, _ := entry["node"].(string)
			gotField, _ := entry["field"].(string)
			gotReason, _ := entry["reason"].(string)
			if gotNode != tc.node || gotField != tc.field || !strings.HasPrefix(gotReason, tc.reason) {
				t.Fatalf("entry = %v, want node %q, field %q, reason starting %q", entry, tc.node, tc.field, tc.reason)
			}
			if entry["code"] != "pipeline.definition_invalid" {
				t.Fatalf("code = %v", entry["code"])
			}
		})
	}
}
