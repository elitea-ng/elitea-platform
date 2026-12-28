package toolkits_test

// The GitHub toolkit's factory additions as the catalogue serves them to the
// toolkit editor (#3870, #3871): the always-draft setting on the settings
// form, the `draft` argument of create_pull_request, and the four CI feedback
// reads in the tool picker, available on the Rust worker; and the milestone
// tools with the `milestone` argument of create_issue and update_issue.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

var githubCIFeedbackTools = []string{
	"get_check_runs_for_ref",
	"get_combined_status_for_ref",
	"list_pull_request_reviews",
	"list_pull_request_review_comments",
}

var githubMilestoneTools = []string{"list_milestones", "create_milestone", "update_milestone"}

func TestTheGitHubSettingsFormOffersAlwaysDraftPullRequestsOffByDefault(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	schema := typeSchemaOf(t, body, "github")
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("github has no properties object: %#v", schema)
	}
	field, ok := properties["always_draft_pull_requests"].(map[string]any)
	if !ok {
		t.Fatalf("github settings have no always_draft_pull_requests; have %v", keysOf(properties))
	}
	if field["type"] != "boolean" || field["default"] != false {
		t.Fatalf("always_draft_pull_requests = %#v, want a boolean that defaults to false", field)
	}
	required, _ := schema["required"].([]any)
	if slices.Contains(required, any("always_draft_pull_requests")) {
		t.Fatalf("required = %v: the setting is optional, a saved toolkit without it stays valid", required)
	}
}

func TestCreatePullRequestServesTheOptionalDraftArgument(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	schema := argumentSchema(t, body, "github", "create_pull_request")
	properties, _ := schema["properties"].(map[string]any)
	draft, ok := properties["draft"].(map[string]any)
	if !ok {
		t.Fatalf("create_pull_request has no draft argument; have %v", keysOf(properties))
	}
	if draft["default"] != false {
		t.Fatalf("draft = %#v, want default false", draft)
	}
	// The SDK's own arguments are all still there.
	for _, name := range []string{"title", "body", "head", "base", "repo_name"} {
		if _, ok := properties[name]; !ok {
			t.Fatalf("create_pull_request lost %q; have %v", name, keysOf(properties))
		}
	}
	required, _ := schema["required"].([]any)
	if slices.Contains(required, any("draft")) {
		t.Fatalf("required = %v: draft is optional", required)
	}
}

func TestTheGitHubToolPickerListsTheCIFeedbackReadsAsAvailable(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	unavailable, _ := metadataOf(t, body, "github")["unavailable_tools"].([]any)
	for _, tool := range githubCIFeedbackTools {
		schema := argumentSchema(t, body, "github", tool)
		properties, _ := schema["properties"].(map[string]any)
		if _, ok := properties["repo_name"]; !ok {
			t.Fatalf("%s has no repo_name argument; have %v", tool, keysOf(properties))
		}
		if slices.Contains(unavailable, any(tool)) {
			t.Fatalf("%s is marked unavailable on the Rust worker: %v", tool, unavailable)
		}
	}
}

func TestTheGitHubToolPickerListsTheMilestoneToolsAsAvailable(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	unavailable, _ := metadataOf(t, body, "github")["unavailable_tools"].([]any)
	for _, tool := range githubMilestoneTools {
		schema := argumentSchema(t, body, "github", tool)
		properties, _ := schema["properties"].(map[string]any)
		if _, ok := properties["repo_name"]; !ok {
			t.Fatalf("%s has no repo_name argument; have %v", tool, keysOf(properties))
		}
		if slices.Contains(unavailable, any(tool)) {
			t.Fatalf("%s is marked unavailable on the Rust worker: %v", tool, unavailable)
		}
	}
	required := func(tool string) []any {
		schema := argumentSchema(t, body, "github", tool)
		list, _ := schema["required"].([]any)
		return list
	}
	if got := required("create_milestone"); !slices.Contains(got, any("title")) {
		t.Fatalf("create_milestone required = %v, want title", got)
	}
	if got := required("update_milestone"); !slices.Contains(got, any("milestone_number")) {
		t.Fatalf("update_milestone required = %v, want milestone_number", got)
	}
}

func TestCreateAndUpdateIssueServeTheOptionalMilestoneArgument(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	for _, tool := range []string{"create_issue", "update_issue"} {
		schema := argumentSchema(t, body, "github", tool)
		properties, _ := schema["properties"].(map[string]any)
		if _, ok := properties["milestone"].(map[string]any); !ok {
			t.Fatalf("%s has no milestone argument; have %v", tool, keysOf(properties))
		}
		// The SDK's own arguments are all still there.
		for _, name := range []string{"title", "body", "labels", "assignees", "repo_name"} {
			if _, ok := properties[name]; !ok {
				t.Fatalf("%s lost %q; have %v", tool, name, keysOf(properties))
			}
		}
		required, _ := schema["required"].([]any)
		if slices.Contains(required, any("milestone")) {
			t.Fatalf("%s required = %v: milestone is optional", tool, required)
		}
	}
}

// A non-boolean always_draft_pull_requests is refused at save with a field
// error; on, off and absent save.
func TestAGitHubToolkitWithANonBooleanAlwaysDraftIsNotSaved(t *testing.T) {
	t.Parallel()
	const base = `"github_configuration": {"elitea_title": "gh", "private": false}, "repository": "o/r"`
	for _, value := range []string{`"true"`, `1`, `{}`, `[]`, `"off"`} {
		repo := &defaultsRecordingRepo{storedType: "github"}
		router := newDefaultsRouter(t, repo)
		created := postToolkit(t, router,
			`{"name": "kit", "type": "github", "settings": {`+base+`, "always_draft_pull_requests": `+value+`}}`)
		assertAlwaysDraftRefused(t, created, "create "+value)

		request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011",
			bytes.NewBufferString(`{"settings": {`+base+`, "always_draft_pull_requests": `+value+`}}`))
		request.Header.Set("Content-Type", "application/json")
		updated := httptest.NewRecorder()
		router.ServeHTTP(updated, request)
		assertAlwaysDraftRefused(t, updated, "update "+value)
		if len(repo.creates)+len(repo.updates) != 0 {
			t.Fatalf("%s: a refused save was written", value)
		}
	}
	for _, value := range []string{`true`, `false`, `null`} {
		repo := &defaultsRecordingRepo{storedType: "github"}
		router := newDefaultsRouter(t, repo)
		if recorder := postToolkit(t, router,
			`{"name": "kit", "type": "github", "settings": {`+base+`, "always_draft_pull_requests": `+value+`}}`); recorder.Code != http.StatusCreated {
			t.Fatalf("%s: status = %d, want 201; body=%s", value, recorder.Code, recorder.Body.String())
		}
	}
	// Another type is not judged by the GitHub rule.
	repo := &defaultsRecordingRepo{storedType: "qtest"}
	if recorder := postToolkit(t, newDefaultsRouter(t, repo),
		`{"name": "q", "type": "qtest", "settings": {"qtest_project_id": 1, "always_draft_pull_requests": "x"}}`); recorder.Code != http.StatusCreated {
		t.Fatalf("qtest status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
}

func assertAlwaysDraftRefused(t *testing.T, recorder *httptest.ResponseRecorder, label string) {
	t.Helper()
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("%s: status = %d, want 400; body=%s", label, recorder.Code, recorder.Body.String())
	}
	var body struct {
		SettingsErrors []struct {
			Loc  []string `json:"loc"`
			Code string   `json:"code"`
		} `json:"settings_errors"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body %s: %v", label, recorder.Body.String(), err)
	}
	if len(body.SettingsErrors) != 1 || body.SettingsErrors[0].Code != string(faults.ToolkitAlwaysDraftInvalid) ||
		len(body.SettingsErrors[0].Loc) != 2 || body.SettingsErrors[0].Loc[1] != "always_draft_pull_requests" {
		t.Fatalf("%s: settings_errors = %+v", label, body.SettingsErrors)
	}
}
