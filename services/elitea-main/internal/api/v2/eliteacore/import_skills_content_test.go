package eliteacore

import (
	"strings"
	"testing"
)

// TestImportedContentIsValidatedLikeEachOtherWrite: the run settings and the
// front matter of an imported version go through the validation of a request,
// and a refusal names the skill and the version (#4958).
func TestImportedContentIsValidatedLikeEachOtherWrite(t *testing.T) {
	t.Run("an unknown run setting is refused and names the skill", func(t *testing.T) {
		_, err := importedOptionalJSONObject(map[string]any{"run_settings": map[string]any{"no_such_setting": true}}, "run_settings", "pr-reviewer", "base")
		if err == nil {
			t.Fatal("an unknown run setting was accepted")
		}
		for _, want := range []string{"pr-reviewer", "base", "run_settings"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %q", err, want)
			}
		}
	})
	t.Run("a front matter with a bad license is refused", func(t *testing.T) {
		_, err := importedOptionalJSONObject(map[string]any{"frontmatter_json": map[string]any{"license": 7}}, "frontmatter_json", "pr-reviewer", "base")
		if err == nil || !strings.Contains(err.Error(), "pr-reviewer") {
			t.Errorf("error = %v, want a refusal that names the skill", err)
		}
	})
	t.Run("a valid value is encoded, a missing one is NULL", func(t *testing.T) {
		got, err := importedOptionalJSONObject(map[string]any{"run_settings": map[string]any{"ignore_project_context": true}}, "run_settings", "s", "base")
		if err != nil || got == nil {
			t.Fatalf("got %v, %v; want the encoded run settings", got, err)
		}
		if none, err := importedOptionalJSONObject(map[string]any{}, "run_settings", "s", "base"); err != nil || none != nil {
			t.Errorf("a missing key gave %v, %v; want NULL", none, err)
		}
	})
}
