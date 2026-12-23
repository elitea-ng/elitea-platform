package toolkits_test

// The Bitbucket settings form as the catalogue serves it (S10-f, #2283):
// project and repository are optional, because every call can name its own
// repository. Only the credential is required.

import (
	"slices"
	"testing"
)

func TestTheBitbucketSettingsFormDoesNotRequireAProjectOrARepository(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	schema := typeSchemaOf(t, body, "bitbucket")
	required, _ := schema["required"].([]any)
	for _, name := range []string{"project", "repository"} {
		if slices.Contains(required, any(name)) {
			t.Errorf("required = %v: %s is optional", required, name)
		}
	}
	if !slices.Contains(required, any("bitbucket_configuration")) {
		t.Errorf("required = %v: the credential is still required", required)
	}
	properties, _ := schema["properties"].(map[string]any)
	for _, name := range []string{"project", "repository"} {
		field, ok := properties[name].(map[string]any)
		if !ok {
			t.Fatalf("bitbucket settings have no %s; have %v", name, keysOf(properties))
		}
		if _, hasDefault := field["default"]; !hasDefault {
			t.Errorf("%s = %#v: a field with no default reads as required in the form", name, field)
		}
	}
}
