package agentmedia

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestParseURLTakesTheProjectGUID(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7).String()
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
