package agentmedia

import (
	"strings"
	"testing"
)

func TestParseURLTakesTheProjectGUID(t *testing.T) {
	project := "0a0b0c0d-0000-4000-8000-00000000000e"
	file := strings.Repeat("ab", 32) + ".png"
	got, name, ext, ok := ParseURL(URLOf(project, file))
	if !ok || got != project || name != file || ext != "png" {
		t.Fatalf("ParseURL = %q %q %q %v", got, name, ext, ok)
	}
	for _, owner := range []string{"7", "1234567", strings.ToUpper(project), ""} {
		if _, _, _, ok := ParseURL(URLOf(owner, file)); ok {
			t.Errorf("%q was taken for a project", owner)
		}
	}
}

// testProject is the project of the URLs in the tests of this package.
const testProject = "00000000-0000-4000-8000-000000000007"
