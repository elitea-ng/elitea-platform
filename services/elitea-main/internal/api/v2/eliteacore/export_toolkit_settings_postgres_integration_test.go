package eliteacore_test

// The settings of a toolkit in an exported document, and what an import and a
// fork do with them: the shared rule (toolkitexport) decides what is kept.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// settingsMarker is an ordinary text, so only the name and the schema of its
// field decide whether it is kept.
const settingsMarker = "settings-marker-value"

func exportCatalogueHandler(t *testing.T, pool *pgxpool.Pool) (*toolkits.Handler, *runtimecomposition.CurrentToolkitCatalogueSnapshot) {
	t.Helper()
	catalogue, err := runtimecomposition.LoadPinnedCurrentToolkitCatalogueSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return toolkits.NewHandler(pool, toolkits.WithCatalogue(catalogue)), catalogue
}

func seedToolkitOn(t *testing.T, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID, toolkitType string, settings map[string]any) objectids.ToolkitID {
	t.Helper()
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	toolID := nestedQueryOne[objectids.ToolkitID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
VALUES ($1, $1, '', $2::jsonb, '{}'::jsonb, '00000000-0000-0000-0000-000000000001', $3, now() AT TIME ZONE 'UTC') RETURNING id`,
		toolkitType, string(encoded), importLinkPrincipal)
	roundTripExec(t, pool, `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT id, 'agent', $2, application_id, now() AT TIME ZONE 'UTC' FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`,
		versionID, toolID)
	return toolID
}

// exportedText is a response body, with every entry of a ZIP unpacked.
func exportedText(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("export status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Content-Type") != "application/zip" {
		return recorder.Body.String()
	}
	archive, err := zip.NewReader(bytes.NewReader(recorder.Body.Bytes()), int64(recorder.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, entry := range archive.File {
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&text, "== %s\n%s\n", entry.Name, content)
	}
	return text.String()
}

func requireNoMarker(t *testing.T, text string, wants ...string) {
	t.Helper()
	if at := strings.Index(text, settingsMarker); at >= 0 {
		t.Errorf("the document keeps a value the schema does not serve: ...%s...", text[max(0, at-120):at+len(settingsMarker)])
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("the document does not carry %q", want)
		}
	}
}

// Each document format of an agent with an attached pipeline.
func TestExportDocumentsFollowTheSettingsSchema(t *testing.T) {
	pool := newImportLinkPool(t)
	exporter, _ := exportCatalogueHandler(t, pool)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true), eliteacore.WithToolkitSettingsExporter(exporter), eliteacore.WithToolkitTypeChecker(exporter))
	seed := seedAgentWithPipeline(t, pool)
	deepID, deepVersionID := nestedSeedApplication(t, pool, "Deep agent", "openai", "Answer.")
	nestedAttach(t, pool, seed.pipelineVersionID, deepID, deepVersionID, "Deep agent")
	publishedID := nestedQueryOne[objectids.ApplicationVersionID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.application_versions
	(application_id, name, status, agent_type, instructions, welcome_message,
	 llm_settings, conversation_starters, author_id, meta, pipeline_settings, created_at)
SELECT application_id, 'v1', 'published', agent_type, instructions, '', llm_settings, '[]'::jsonb, author_id, meta, pipeline_settings, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000001.application_versions WHERE id = $1 RETURNING id`, seed.agentVersionID)
	nestedAttach(t, pool, publishedID, seed.pipelineID, seed.pipelineVersionID, "QA porter pipe")

	for _, versionID := range []objectids.ApplicationVersionID{seed.pipelineVersionID, deepVersionID} {
		seedToolkitOn(t, pool, versionID, "yagmail", map[string]any{"username": "kept-user", "password": settingsMarker})
		seedToolkitOn(t, pool, versionID, "azure_search", map[string]any{"index_name": "kept-index", "openai_api_key": settingsMarker})
		seedToolkitOn(t, pool, versionID, "mcp", map[string]any{"url": "https://mcp.example.test/mcp", "headers": map[string]any{"X-Anything": settingsMarker}})
		seedToolkitOn(t, pool, versionID, "not_a_type", map[string]any{"anything": settingsMarker})
	}

	wants := []string{"kept-user", "kept-index", "https://mcp.example.test/mcp", toolkitexport.Withheld}
	for name, query := range map[string]string{
		"json": "", "json file": "?as_file=true", "markdown": "?format=md",
		"base version":      fmt.Sprintf("?format=md&follow_version_ids=%s", seed.agentVersionID),
		"published version": fmt.Sprintf("?format=md&follow_version_ids=%s", publishedID),
	} {
		t.Run(name, func(t *testing.T) {
			requireNoMarker(t, exportedText(t, exportWithQuery(t, handler, seed.agentID, query)), wants...)
		})
	}
	t.Run("the pipeline alone", func(t *testing.T) {
		requireNoMarker(t, exportedText(t, exportWithQuery(t, handler, seed.pipelineID, "?format=md")), wants...)
	})
	t.Run("fork document", func(t *testing.T) {
		requireNoMarker(t, exportedText(t, exportWithQuery(t, handler, seed.pipelineID, "?fork=true")), wants...)
	})
}

// markedSettings fills every field of a type with a value that the shared rule
// replaces, declared or not.
func markedSettings(properties map[string]any) map[string]any {
	settings := map[string]any{
		"undeclared_text":     settingsMarker,
		"undeclared_nested":   map[string]any{"list": []any{map[string]any{"value": settingsMarker}}},
		"password":            settingsMarker,
		"headers":             map[string]any{"Authorization": "Bearer " + settingsMarker, "X-Other": settingsMarker},
		"other_configuration": map[string]any{"elitea_title": "kept title", "token": settingsMarker, "field": settingsMarker},
	}
	for name, raw := range properties {
		if name == "selected_tools" {
			continue
		}
		property, _ := raw.(map[string]any)
		encoded, _ := json.Marshal(property)
		schema := string(encoded)
		switch {
		case strings.Contains(schema, `"secret":true`), strings.Contains(schema, `"format":"password"`):
			settings[name] = settingsMarker
		case strings.Contains(schema, `"type":"object"`), strings.Contains(schema, `"$ref"`):
			settings[name] = map[string]any{"api_key": settingsMarker, "plain": settingsMarker}
		case strings.Contains(schema, `"type":"array"`):
			settings[name] = []any{"https://user:" + settingsMarker + "@example.test"}
		default:
			settings[name] = "https://user:" + settingsMarker + "@example.test/path"
		}
	}
	return settings
}

func TestExportOfEveryToolkitTypeFollowsItsSchema(t *testing.T) {
	pool := newImportLinkPool(t)
	exporter, catalogue := exportCatalogueHandler(t, pool)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true), eliteacore.WithToolkitSettingsExporter(exporter), eliteacore.WithToolkitTypeChecker(exporter))
	seed := seedAgentWithPipeline(t, pool)

	served := servedToolkitTypes(t, exporter)
	types := catalogue.ToolkitTypes()
	for toolkitType := range served {
		types = append(types, toolkitType)
	}
	sort.Strings(types)
	types = append(types, "mcp_not_in_catalogue", "not_a_type")
	seen := map[string]bool{"application": true}
	for _, toolkitType := range types {
		if seen[toolkitType] {
			continue
		}
		seen[toolkitType] = true
		properties := map[string]any{}
		if entry, _, found, err := catalogue.ToolkitCatalogueEntry(toolkitType); err != nil {
			t.Fatal(err)
		} else if found {
			for name, property := range asMap(entry["properties"]) {
				properties[name] = property
			}
		}
		for name, property := range asMap(served[toolkitType]["properties"]) {
			properties[name] = property
		}
		seedToolkitOn(t, pool, seed.pipelineVersionID, toolkitType, markedSettings(properties))
	}
	if len(seen) < 50 {
		t.Fatalf("only %d toolkit types were read; the test covers less than the catalogue", len(seen))
	}
	for _, query := range []string{"", "?format=md"} {
		requireNoMarker(t, exportedText(t, exportWithQuery(t, handler, seed.agentID, query)), "kept title", "not_a_type")
	}
}

func asMap(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func servedToolkitTypes(t *testing.T, handler *toolkits.Handler) map[string]map[string]any {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ListTypeSchemas(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	var served map[string]map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &served); err != nil || len(served) == 0 {
		t.Fatalf("read the served types: %v %s", err, recorder.Body.String())
	}
	return served
}

// The import of such an export lands, and the answer names each field the
// person fills in. A file from an older release lands the same way.
func TestImportNamesTheSettingsAnExportWithheld(t *testing.T) {
	pool := newImportLinkPool(t)
	exporter, _ := exportCatalogueHandler(t, pool)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true), eliteacore.WithToolkitSettingsExporter(exporter), eliteacore.WithToolkitTypeChecker(exporter))
	seed := seedRoundTripAgent(t, pool)
	roundTripExec(t, pool, `DELETE FROM p_00000000000000000000000000000001.entity_tool_mapping`)
	seedToolkitOn(t, pool, seed.versionID, "mcp", map[string]any{
		"url": "https://mcp.example.test/mcp", "client_secret": settingsMarker,
		"headers": map[string]any{"X-Anything": settingsMarker},
	})

	document := exportRoundTrip(t, handler, seed.applicationID, http.StatusOK)
	requireDropped(t, pool, importEntities(t, handler, roundTripImportBody(t, document)), "client_secret", "headers.X-Anything")

	older := []any{map[string]any{
		"entity": "toolkits", "name": "older", "type": "yagmail", "import_uuid": "older",
		"settings": map[string]any{"username": "kept-user", "password": settingsMarker},
	}}
	requireDropped(t, pool, importEntities(t, handler, older), "password")
}

func importEntities(t *testing.T, handler *eliteacore.Handler, entities []any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(entities)
	if err != nil {
		t.Fatal(err)
	}
	recorder := importLinkDoRaw(t, importLinkRouter(handler), string(encoded))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("import status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func requireDropped(t *testing.T, pool *pgxpool.Pool, body map[string]any, fields ...string) {
	t.Helper()
	imported, _ := asMap(body["result"])["toolkits"].([]any)
	if len(imported) != 1 {
		t.Fatalf("imported toolkits = %v, want one", body)
	}
	toolkit := asMap(imported[0])
	if got := fmt.Sprint(toolkit["dropped_settings"]); toolkit["needs_connection"] != true || got != fmt.Sprint(fields) {
		t.Errorf("needs_connection = %v, dropped_settings = %s, want %v", toolkit["needs_connection"], got, fields)
	}
	idText, _ := toolkit["id"].(string)
	id, ok := objectids.Param[objectids.ToolkitID](idText)
	if !ok {
		t.Fatalf("imported toolkit id = %v", toolkit["id"])
	}
	if held := nestedQueryInt(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1 AND
		(settings::text LIKE '%' || $2 || '%' OR settings::text LIKE '%withheld_on_export%')`, id, settingsMarker); held != 0 {
		t.Error("the imported row holds a value the import dropped")
	}
}

// A fork writes the toolkit without the withheld values and says which.
func TestForkNamesTheSettingsItsDocumentWithheld(t *testing.T) {
	pool := newImportLinkPool(t)
	recorder := forkDo(t, forkRouter(eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true)), true), map[string]any{
		"applications": forkBody("api_token")["applications"],
		"toolkits": []any{map[string]any{"name": "mail", "type": "yagmail", "import_uuid": "tk", "settings": map[string]any{
			"username": "kept-user", "password": toolkitexport.Withheld, "api_key": settingsMarker, "token": "{{secret.mine}}",
		}}},
	})
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	requireDropped(t, pool, body, "api_key", "password")
	if kept := nestedQueryInt(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools
		WHERE settings = '{"username": "kept-user", "token": "{{secret.mine}}"}'::jsonb`); kept != 1 {
		t.Error("the forked row lost a setting it should keep")
	}
}

func TestPublishedAgentDetailFollowsTheSettingsSchema(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true))
	appID, versionID := nestedSeedApplication(t, pool, "Published", "openai", "Answer.")
	roundTripExec(t, pool, `UPDATE p_00000000000000000000000000000001.application_versions SET status = 'published' WHERE id = $1`, versionID)
	seedToolkitOn(t, pool, versionID, "mcp", map[string]any{
		"url": "https://mcp.example.test/mcp", "client_secret": settingsMarker, "headers": map[string]any{"X-Anything": settingsMarker},
	})
	router := chi.NewRouter()
	router.Get("/public_application/prompt_lib/{applicationID}", handler.PublicApplications)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/public_application/prompt_lib/%s", appID), nil))
	requireNoMarker(t, exportedText(t, recorder), "https://mcp.example.test/mcp")
}
