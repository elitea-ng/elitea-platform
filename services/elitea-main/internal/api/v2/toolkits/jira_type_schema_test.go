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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
// reference plus the inline url/username/password the override declared. The
// old form declared password as a plain string, so a row can hold it in plain
// text.
func legacyJiraSettings() map[string]any {
	return map[string]any{
		"jira_configuration": map[string]any{"id": 1, "name": "autotest-credential"},
		"url":                "https://jira.example.test",
		"username":           "svc-elitea",
		"password":           "hunter2-plaintext-password",
		"selected_tools":     []any{"search_using_jql"},
	}
}

func TestJiraToolkitSavedWithInlineFieldsStillLoadsAndSaves(t *testing.T) {
	t.Parallel()
	repo := newLifecycleRepo()
	repo.rows[objectids.ToolkitIDFromTestNumber(7).String()] = map[string]any{
		"id": objectids.ToolkitIDFromTestNumber(7).String(), "name": "legacy-jira", "type": "jira", "settings": legacyJiraSettings(),
	}
	router := lifecycleRouter(repo, catalogueOptions(t, "rust")...)

	read := doJSON(t, router, http.MethodGet, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007", nil)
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

	// The edit form re-posts what it loaded, plaintext password included,
	// plus the fields it now shows. The save is accepted, not refused as a
	// plaintext credential on a field the form no longer shows.
	edited := legacyJiraSettings()
	edited["api_version"] = "2"
	edited["labels"] = "elitea"
	update := doJSON(t, router, http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007", map[string]any{
		"name": "legacy-jira", "type": "jira", "settings": edited,
	})
	if update.Code != http.StatusOK {
		t.Fatalf("save legacy Jira toolkit: status=%d body=%s", update.Code, update.Body.String())
	}
	stored, err := repo.GetToolkit(t.Context(), objectids.ProjectIDFromTestNumber(1).String(), objectids.ToolkitIDFromTestNumber(7).String())
	if err != nil {
		t.Fatal(err)
	}
	storedSettings, _ := stored["settings"].(map[string]any)
	if storedSettings["api_version"] != "2" || storedSettings["labels"] != "elitea" || storedSettings["jira_configuration"] == nil {
		t.Errorf("save did not carry the new fields and the credential: %v", storedSettings)
	}
	for _, key := range []string{"url", "username", "password"} {
		if _, present := storedSettings[key]; present {
			t.Errorf("save kept the retired inline %s", key)
		}
	}
	if _, present := edited["password"]; !present {
		t.Error("the save wrote to the caller's settings map")
	}

	// A create through an old client is accepted the same way.
	created := doJSON(t, router, http.MethodPost, "/tools/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{
		"name": "legacy-jira-create", "type": "jira", "settings": legacyJiraSettings(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create with inline fields: status=%d body=%s", created.Code, created.Body.String())
	}
	if _, present := repo.created[0]["settings"].(map[string]any)["password"]; present {
		t.Error("create stored the retired inline password")
	}
}

// custom_headers is a declared, non-secret setting since jira is served from
// the catalogue. A plaintext token in a header is still refused, as it was
// when the key was undeclared; a vault reference and an ordinary header are
// stored.
func TestJiraCustomHeadersRefuseAPlaintextCredential(t *testing.T) {
	t.Parallel()
	router := lifecycleRouter(newLifecycleRepo(), catalogueOptions(t, "rust")...)
	save := func(headers map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return doJSON(t, router, http.MethodPost, "/tools/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{
			"name": "jira-headers", "type": "jira",
			"settings": map[string]any{
				"jira_configuration": map[string]any{"id": 1, "name": "autotest-credential"},
				"custom_headers":     headers,
			},
		})
	}
	for _, headers := range []map[string]any{
		{"Authorization": "Bearer ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		{"X-Api-Key": "sk-abcdefghijklmnopqrstuvwxyz0123456789"},
	} {
		if recorder := save(headers); recorder.Code != http.StatusBadRequest {
			t.Errorf("headers %v: status=%d body=%s, want 400", keysOf(headers), recorder.Code, recorder.Body.String())
		}
	}
	for _, headers := range []map[string]any{
		{"X-Tenant-Id": "acme"},
		{"X-Api-Key": "{{secret.jira_gateway}}"},
	} {
		if recorder := save(headers); recorder.Code != http.StatusCreated {
			t.Errorf("headers %v: status=%d body=%s, want 201", keysOf(headers), recorder.Code, recorder.Body.String())
		}
	}
}
