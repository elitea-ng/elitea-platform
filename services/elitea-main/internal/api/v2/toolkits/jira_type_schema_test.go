package toolkits_test

// The served Jira type schema (#3918).
//
// A hand-written override in handler.go used to win over the pinned catalogue
// entry for jira. It declared inline url, username and password, which no
// runtime reads, and it hid the six settings the Jira family does read. These
// tests pin the catalogue schema as the one served, and pin that a toolkit
// saved with the old inline keys still loads and saves.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
)

func servedJiraSchema(t *testing.T) map[string]any {
	t.Helper()
	h := toolkits.NewHandlerWithRepo(&mockRepo{}, catalogueOptions(t, "rust")...)
	recorder := httptest.NewRecorder()
	h.ListTypeSchemas(recorder, httptest.NewRequest(http.MethodGet, "/?type=jira", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return typeSchemaOf(t, body, "jira")
}

func TestJiraTypeSchemaServesTheSettingsTheRuntimeReads(t *testing.T) {
	t.Parallel()
	schema := servedJiraSchema(t)
	properties, _ := schema["properties"].(map[string]any)

	for _, field := range []string{
		"jira_configuration", "api_version", "limit", "labels",
		"verify_ssl", "additional_fields", "custom_headers",
	} {
		if properties[field] == nil {
			t.Errorf("Jira schema omits %s; have %v", field, keysOf(properties))
		}
	}
	for _, field := range []string{"url", "username", "password"} {
		if properties[field] != nil {
			t.Errorf("Jira schema still serves the unused inline %s field", field)
		}
	}
	apiVersion, _ := properties["api_version"].(map[string]any)
	if got := apiVersion["enum"]; !reflect.DeepEqual(got, []any{"Auto", "2", "3"}) {
		t.Errorf("api_version enum = %v, want [Auto 2 3]", got)
	}
	if required, _ := schema["name_required"].(bool); !required {
		t.Error("Jira schema does not require a toolkit name")
	}
}

// legacyJiraSettings is a toolkit saved through the old form: a credential
// reference plus the inline url/username/password the override declared.
func legacyJiraSettings() map[string]any {
	return map[string]any{
		"jira_configuration": map[string]any{"id": 1, "name": "autotest-credential"},
		"url":                "https://jira.example.test",
		"username":           "svc-elitea",
		"password":           "{{secret.0123456789abcdef0123456789abcdef}}",
		"selected_tools":     []any{"search_using_jql"},
	}
}

func TestJiraToolkitSavedWithInlineFieldsStillLoadsAndSaves(t *testing.T) {
	t.Parallel()
	repo := newLifecycleRepo()
	repo.rows["7"] = map[string]any{
		"id": "7", "name": "legacy-jira", "type": "jira", "settings": legacyJiraSettings(),
	}
	router := lifecycleRouter(repo, catalogueOptions(t, "rust")...)

	read := doJSON(t, router, http.MethodGet, "/tool/prompt_lib/1/7", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read legacy Jira toolkit: status=%d body=%s", read.Code, read.Body.String())
	}
	var row map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	settings, _ := row["settings"].(map[string]any)
	if settings["url"] != "https://jira.example.test" || settings["username"] != "svc-elitea" {
		t.Errorf("legacy inline fields were not kept on read: %v", settings)
	}

	// The edit form re-posts what it loaded plus the fields it now shows.
	edited := legacyJiraSettings()
	edited["api_version"] = "2"
	edited["labels"] = "elitea"
	update := doJSON(t, router, http.MethodPut, "/tool/prompt_lib/1/7", map[string]any{
		"name": "legacy-jira", "type": "jira", "settings": edited,
	})
	if update.Code != http.StatusOK {
		t.Fatalf("save legacy Jira toolkit: status=%d body=%s", update.Code, update.Body.String())
	}
	stored, err := repo.GetToolkit(t.Context(), "1", "7")
	if err != nil {
		t.Fatal(err)
	}
	storedSettings, _ := stored["settings"].(map[string]any)
	if storedSettings["api_version"] != "2" || storedSettings["url"] != "https://jira.example.test" {
		t.Errorf("save did not carry the new and the legacy fields: %v", storedSettings)
	}
}
