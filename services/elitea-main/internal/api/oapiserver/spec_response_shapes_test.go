package oapiserver_test

// Response-SHAPE conformance for api/openapi/v2.yaml.
//
// oapiserver.Conformance (conformance_test.go) compares method+path
// registrations only. It never opens a response schema, so a spec that
// describes the wrong body passes it. Four such divergences shipped, and each
// one is pinned below.
//
// The cost of a wrong response shape is not cosmetic. orval generates the web
// client from this file, so a wrong schema becomes a wrong TypeScript type on
// every caller, and a zod parse against it throws on a correct server answer.

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"

	generated "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/generated"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
)

// shapeSpecPath is api/openapi/v2.yaml relative to this package directory.
const shapeSpecPath = "../../../api/openapi/v2.yaml"

type specDocument struct {
	Paths      map[string]map[string]any `yaml:"paths"`
	Components struct {
		Schemas map[string]any `yaml:"schemas"`
	} `yaml:"components"`
}

func loadShapeSpec(t *testing.T) specDocument {
	t.Helper()
	raw, err := os.ReadFile(shapeSpecPath)
	if err != nil {
		t.Fatalf("read %s: %v", shapeSpecPath, err)
	}
	var document specDocument
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse %s: %v", shapeSpecPath, err)
	}
	if len(document.Paths) == 0 {
		t.Fatalf("%s declares no paths", shapeSpecPath)
	}
	return document
}

// httpMethods are the operation keys a path item may hold. Everything else in
// a path item (parameters, summary) is not an operation.
var httpMethods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

// operationsOf returns the operations of one path item, keyed by method.
func operationsOf(item map[string]any) map[string]map[string]any {
	found := map[string]map[string]any{}
	for _, method := range httpMethods {
		operation, ok := item[method].(map[string]any)
		if ok {
			found[method] = operation
		}
	}
	return found
}

// responsesOf returns the operation's responses block.
func responsesOf(operation map[string]any) map[string]any {
	responses, _ := operation["responses"].(map[string]any)
	return responses
}

// findOperation returns the operation with the given operationId.
func findOperation(t *testing.T, document specDocument, operationID string) map[string]any {
	t.Helper()
	for _, item := range document.Paths {
		for _, operation := range operationsOf(item) {
			if operation["operationId"] == operationID {
				return operation
			}
		}
	}
	t.Fatalf("v2.yaml declares no operation %q", operationID)
	return nil
}

// jsonSchemaRef returns the $ref of a response's application/json schema, or
// "" when the response has no inline JSON schema (a $ref'd response component,
// or a schema that is not a bare $ref).
func jsonSchemaRef(response any) string {
	body, ok := response.(map[string]any)
	if !ok {
		return ""
	}
	content, ok := body["content"].(map[string]any)
	if !ok {
		return ""
	}
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		return ""
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		return ""
	}
	ref, _ := schema["$ref"].(string)
	return ref
}

// TestListProjectsDocumentsTheStructTheHandlerMarshals pins the project
// listing's 200 body against the Go struct that produces it.
//
// THE DEFECT. components/schemas/Project declared
// `required: [id, name, status, suspended]` with `status` as an
// `active|suspended` enum. internal/api/v2/projects/handler.go's Project
// struct has no status field, and it does carry owner_id, plugins,
// keycloak_groups, create_success and groups, none of which the schema
// declared. A live GET /api/v2/projects/project/default therefore failed
// validation against its own spec on the missing required `status`, and the
// generated TypeScript type promised a field the server never sends.
//
// EVIDENCE. The keys below come from marshaling the real struct, so the test
// cannot drift away from the handler.
func TestListProjectsDocumentsTheStructTheHandlerMarshals(t *testing.T) {
	document := loadShapeSpec(t)
	operation := findOperation(t, document, "listProjects")

	success, ok := responsesOf(operation)["200"].(map[string]any)
	if !ok {
		t.Fatal("listProjects declares no 200 response")
	}
	content, _ := success["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, _ := media["schema"].(map[string]any)
	if schema["type"] != "array" {
		t.Fatalf("listProjects 200 is not an array: %v", schema["type"])
	}
	items, _ := schema["items"].(map[string]any)
	ref, _ := items["$ref"].(string)
	const prefix = "#/components/schemas/"
	if !strings.HasPrefix(ref, prefix) {
		t.Fatalf("listProjects 200 items is not a schema reference: %q", ref)
	}
	name := strings.TrimPrefix(ref, prefix)

	target, ok := document.Components.Schemas[name].(map[string]any)
	if !ok {
		t.Fatalf("v2.yaml has no schema %q", name)
	}

	// The Go struct is the producer, so its JSON keys are the contract.
	encoded, err := json.Marshal(v2projects.Project{})
	if err != nil {
		t.Fatalf("marshal projects.Project: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("decode the marshaled struct: %v", err)
	}
	wanted := make([]string, 0, len(body))
	for key := range body {
		wanted = append(wanted, key)
	}
	sort.Strings(wanted)

	declared := make([]string, 0, len(wanted))
	properties, _ := target["properties"].(map[string]any)
	for key := range properties {
		declared = append(declared, key)
	}
	sort.Strings(declared)
	if strings.Join(declared, ",") != strings.Join(wanted, ",") {
		t.Fatalf("schema %q declares properties %v, but the handler marshals %v",
			name, declared, wanted)
	}

	required := make([]string, 0, len(wanted))
	for _, value := range target["required"].([]any) {
		required = append(required, value.(string))
	}
	sort.Strings(required)
	if strings.Join(required, ",") != strings.Join(wanted, ",") {
		t.Fatalf("schema %q requires %v, but the handler always marshals %v",
			name, required, wanted)
	}
}

func TestProjectContextDocumentsTheCurrentFiveFieldBuilderContract(t *testing.T) {
	document := loadShapeSpec(t)
	target, ok := document.Components.Schemas["ProjectContext"].(map[string]any)
	if !ok {
		t.Fatal("v2.yaml has no ProjectContext schema")
	}

	wire, err := json.Marshal(generated.ProjectContext{})
	if err != nil {
		t.Fatalf("marshal generated ProjectContext: %v", err)
	}
	var generatedFields map[string]any
	if err := json.Unmarshal(wire, &generatedFields); err != nil {
		t.Fatalf("decode generated ProjectContext: %v", err)
	}
	wantFields := []string{"activation_description", "content", "enabled", "id", "updated_at"}
	gotFields := make([]string, 0, len(generatedFields))
	for name := range generatedFields {
		gotFields = append(gotFields, name)
	}
	sort.Strings(gotFields)
	if strings.Join(gotFields, ",") != strings.Join(wantFields, ",") {
		t.Fatalf("generated ProjectContext fields = %v, want %v", gotFields, wantFields)
	}

	requiredValues, ok := target["required"].([]any)
	if !ok {
		t.Fatalf("ProjectContext required fields = %#v", target["required"])
	}
	required := make([]string, 0, len(requiredValues))
	for _, value := range requiredValues {
		required = append(required, value.(string))
	}
	sort.Strings(required)
	if strings.Join(required, ",") != strings.Join(wantFields, ",") {
		t.Fatalf("ProjectContext required fields = %v, want %v", required, wantFields)
	}

	properties := target["properties"].(map[string]any)
	if properties["content"].(map[string]any)["maxLength"] != 2500 ||
		properties["activation_description"].(map[string]any)["maxLength"] != 300 {
		t.Fatalf("ProjectContext bounds = %#v", properties)
	}
	deleted := findOperation(t, document, "deleteProjectContext")
	if _, ok := responsesOf(deleted)["204"]; !ok {
		t.Fatalf("deleteProjectContext responses = %#v", responsesOf(deleted))
	}
}

// TestArtifact404sUseTheNestedErrorEnvelope pins the artifact 404 body.
//
// THE DEFECT. Fourteen artifact operations referenced the shared
// #/components/responses/404, which resolves to ErrorResponse — the FLAT
// {"error": "<string>"}. Every artifact 404 is produced by
// internal/api/v2/artifacts/handler.go's writeError, which writes the NESTED
// {"error":{"code","message"}} of components/schemas/Error. The same
// operations already documented 400/403/409 with the nested schema, so only
// 404 — the one status that is always handler-produced — was wrong.
func TestArtifact404sUseTheNestedErrorEnvelope(t *testing.T) {
	document := loadShapeSpec(t)

	checked := 0
	for path, item := range document.Paths {
		if !strings.HasPrefix(path, "/artifacts/") {
			continue
		}
		for method, operation := range operationsOf(item) {
			notFound, ok := responsesOf(operation)["404"]
			if !ok {
				continue
			}
			checked++
			if ref, isRef := notFound.(map[string]any)["$ref"]; isRef {
				t.Errorf("%s %s: 404 points at the shared response %v, which is the "+
					"flat {\"error\": string}; the handler writes the nested envelope",
					strings.ToUpper(method), path, ref)
				continue
			}
			if got := jsonSchemaRef(notFound); got != "#/components/schemas/Error" {
				t.Errorf("%s %s: 404 schema is %q, want #/components/schemas/Error",
					strings.ToUpper(method), path, got)
			}
		}
	}
	// A refactor that renames the paths must not turn this test into a no-op.
	if checked < 14 {
		t.Fatalf("only %d artifact 404 responses were checked, want at least 14", checked)
	}
}

// TestListRegisteredMcpServersDeclaresItsSuccess pins the tools_list contract.
//
// THE DEFECT. The operation declared only 401/403/501 and its description said
// it "always answers 501". Issue 335 replaced that refusal with a durable read:
// internal/api/v2/mcp/registry.go answers 200 with a JSON array. Because the
// spec declared no 2xx, orval collapsed the response type to an error-only
// union, so no TypeScript caller could read the list without a cast, and orval
// emitted no MSW handler for the operation at all.
func TestListRegisteredMcpServersDeclaresItsSuccess(t *testing.T) {
	document := loadShapeSpec(t)
	responses := responsesOf(findOperation(t, document, "listRegisteredMcpServers"))

	success, ok := responses["200"].(map[string]any)
	if !ok {
		t.Fatal("listRegisteredMcpServers declares no 200: the handler answers 200 " +
			"with a JSON array (internal/api/v2/mcp/registry.go)")
	}
	if _, unreachable := responses["501"]; unreachable {
		t.Error("listRegisteredMcpServers still declares 501, which no code path produces")
	}
	content, _ := success["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, _ := media["schema"].(map[string]any)
	if schema["type"] != "array" {
		t.Fatalf("the 200 body is not a bare array: %v — the SDK parses the body "+
			"directly as a list, so an envelope would break every worker", schema["type"])
	}

	// tools_call is the control. It still answers 501, so a change that deleted
	// every 501 in the file would be caught here rather than read as a pass.
	callResponses := responsesOf(findOperation(t, document, "callRegisteredMcpServerTool"))
	if _, ok := callResponses["501"]; !ok {
		t.Error("callRegisteredMcpServerTool lost its 501: that endpoint really is " +
			"unimplemented (ToolRegistryUnavailableReason)")
	}
}

// TestSecretsVaultsAreSeparateOperations pins the secrets contract: the project
// vault and the global vault are two sets of operations, none answers 501, and
// an operation of the global vault takes no project.
func TestSecretsVaultsAreSeparateOperations(t *testing.T) {
	document := loadShapeSpec(t)
	for _, operationID := range []string{
		"listSecrets", "createSecret", "showSecret", "updateSecret", "deleteSecret", "hideSecret",
		"listGlobalSecrets", "showGlobalSecret", "createGlobalSecret", "updateGlobalSecret", "deleteGlobalSecret",
	} {
		if _, unreachable := responsesOf(findOperation(t, document, operationID))["501"]; unreachable {
			t.Errorf("%s declares 501, which no secrets route answers", operationID)
		}
	}
	for path := range document.Paths {
		if strings.HasPrefix(path, "/secrets/") && strings.Contains(path, "/administration") && strings.Contains(path, "{projectID}") {
			t.Errorf("%s: the global vault belongs to no project", path)
		}
	}
}

// listSuccessSchema returns the resolved 200 schema of the GET of path.
func listSuccessSchema(t *testing.T, path string) *openapi3.Schema {
	t.Helper()
	loader := openapi3.NewLoader()
	document, err := loader.LoadFromFile(shapeSpecPath)
	if err != nil {
		t.Fatalf("load %s: %v", shapeSpecPath, err)
	}
	item := document.Paths.Find(path)
	if item == nil || item.Get == nil {
		t.Fatalf("v2.yaml declares no GET %s", path)
	}
	response := item.Get.Responses.Status(http.StatusOK)
	if response == nil || response.Value == nil {
		t.Fatalf("GET %s declares no 200 response", path)
	}
	media := response.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil || media.Schema.Value == nil {
		t.Fatalf("the 200 response of GET %s declares no JSON schema", path)
	}
	return media.Schema.Value
}

// TestSecretListsAcceptTheirOwnRowsOnly pins the 200 body of the two secret
// lists: each accepts the empty list its handler answers for a vault that does
// not exist yet, and the rows of its own vault, and refuses the rows of the
// other one.
func TestSecretListsAcceptTheirOwnRowsOnly(t *testing.T) {
	projectRow := []any{map[string]any{
		"name": "token", "secret_name": "{{secret.token}}", "is_default": false,
	}}
	globalRow := []any{map[string]any{"name": "token", "secret": "******"}}
	for path, rows := range map[string]struct{ own, other []any }{
		"/secrets/secrets/default/{projectID}": {own: projectRow, other: globalRow},
		"/secrets/secrets/administration":      {own: globalRow, other: projectRow},
	} {
		schema := listSuccessSchema(t, path)
		if err := schema.VisitJSON([]any{}); err != nil {
			t.Errorf("%s: the 200 schema rejects the empty list: %v", path, err)
		}
		if err := schema.VisitJSON(rows.own); err != nil {
			t.Errorf("%s: the 200 schema rejects its own row: %v", path, err)
		}
		if schema.VisitJSON(rows.other) == nil {
			t.Errorf("%s: the 200 schema accepts a row of the other vault", path)
		}
	}
}
