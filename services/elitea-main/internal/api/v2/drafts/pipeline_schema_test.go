package drafts

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

const pipelineFixture = "testdata/pipeline_definition.schema.json"

func servedPipelineSchema(t *testing.T) (PipelineSchemas, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewHandler(nil).GetPipelineSchema(recorder, httptest.NewRequest(http.MethodGet, "/pipeline_schema/prompt_lib/7", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var served PipelineSchemas
	if err := json.Unmarshal(recorder.Body.Bytes(), &served); err != nil {
		t.Fatal(err)
	}
	return served, recorder
}

// The served schema and the checked-in fixture agree byte for byte. A change of
// the PipelineDefinition component is a change of the fixture in the same commit:
// UPDATE_GOLDEN=1 go test ./internal/api/v2/drafts -run TestThePipelineSchema
func TestThePipelineSchemaAgreesWithTheFixtureByteForByte(t *testing.T) {
	served, recorder := servedPipelineSchema(t)
	path := filepath.FromSlash(pipelineFixture)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, append([]byte(served.PipelineDefinition), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	if !bytes.Equal(bytes.TrimRight(want, "\n"), served.PipelineDefinition) {
		t.Fatalf("the served pipeline schema differs from %s; run with UPDATE_GOLDEN=1 and review the change\n served %s\n fixture %s",
			pipelineFixture, served.PipelineDefinition, want)
	}
	if len(served.SchemaVersion) != 12 || recorder.Header().Get("ETag") != `"`+served.SchemaVersion+`"` {
		t.Fatalf("schema_version = %q etag = %q", served.SchemaVersion, recorder.Header().Get("ETag"))
	}
	again := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/pipeline_schema/prompt_lib/7", nil)
	request.Header.Set("If-None-Match", recorder.Header().Get("ETag"))
	NewHandler(nil).GetPipelineSchema(again, request)
	if again.Code != http.StatusNotModified {
		t.Fatalf("a matching If-None-Match answered %d", again.Code)
	}
}

// The node types of the schema are the ones the editor admits.
func TestThePipelineSchemaListsTheAdmittedNodeTypes(t *testing.T) {
	served, _ := servedPipelineSchema(t)
	var schema struct {
		Properties struct {
			Nodes struct {
				Items struct {
					Properties struct {
						Type struct {
							Enum []string `json:"enum"`
						} `json:"type"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"nodes"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(served.PipelineDefinition, &schema); err != nil {
		t.Fatal(err)
	}
	got := append([]string{}, schema.Properties.Nodes.Items.Properties.Type.Enum...)
	sort.Strings(got)
	if want := pipelinelimits.AdmittedNodeTypes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("schema node types = %v, admitted = %v", got, want)
	}
}

func TestThePipelineSchemaChecksTheModelsAnswer(t *testing.T) {
	good := map[string]any{
		"state":       map[string]any{"text": "str"},
		"entry_point": "a",
		"nodes":       []any{map[string]any{"id": "a", "type": "llm"}},
	}
	if err := validatePipelineDefinition(good); err != nil {
		t.Fatalf("a valid answer was refused: %v", err)
	}
	for name, mutate := range map[string]func(map[string]any){
		"no entry point":    func(m map[string]any) { delete(m, "entry_point") },
		"no nodes":          func(m map[string]any) { m["nodes"] = []any{} },
		"a node type":       func(m map[string]any) { m["nodes"] = []any{map[string]any{"id": "a", "type": "loop"}} },
		"a node without id": func(m map[string]any) { m["nodes"] = []any{map[string]any{"type": "llm"}} },
	} {
		t.Run(name, func(t *testing.T) {
			answer := map[string]any{}
			for k, v := range good {
				answer[k] = v
			}
			mutate(answer)
			err := validatePipelineDefinition(answer)
			if err == nil || !strings.Contains(err.Error(), "PipelineDefinition") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
