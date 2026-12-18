package toolkits_test

// The GitHub toolkit's factory additions as the catalogue serves them to the
// toolkit editor (#3870, #3871): the always-draft setting on the settings
// form, the `draft` argument of create_pull_request, and the four CI feedback
// reads in the tool picker, available on the Rust worker.

import (
	"slices"
	"testing"
)

var githubCIFeedbackTools = []string{
	"get_check_runs_for_ref",
	"get_combined_status_for_ref",
	"list_pull_request_reviews",
	"list_pull_request_review_comments",
}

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
