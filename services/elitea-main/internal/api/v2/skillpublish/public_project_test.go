package skillpublish

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The publish surface reads the public project from the one source of the
// server: the canonical variable, its deprecated aliases, and the value that
// upgradesettings.Apply puts in the environment (the stored default of an empty
// setting). A text that is no GUID names no project.
func TestThePublishSurfaceReadsThePublicProjectFromTheSharedSource(t *testing.T) {
	names := []string{"ELITEA_AI_PROJECT_ID", "AI_PROJECT_ID", "PUBLIC_PROJECT_ID", "SHARED_PROJECT_ID"}
	clear := func() {
		for _, n := range names {
			t.Setenv(n, "")
		}
	}
	want := objectids.ProjectIDFromTestNumber(4)

	clear()
	if got := publicProjectID(); got != "" {
		t.Fatalf("nothing set: %q", got)
	}
	if _, ok := publicProjectTyped(); ok {
		t.Fatal("nothing set must give no typed project")
	}

	t.Setenv("ELITEA_AI_PROJECT_ID", want.String()) // what Apply puts in place of an empty setting
	if got := publicProjectID(); got != want.String() {
		t.Fatalf("canonical variable: %q", got)
	}
	if got, ok := publicProjectTyped(); !ok || got != want {
		t.Fatalf("typed: %v %v", got, ok)
	}

	clear()
	t.Setenv("PUBLIC_PROJECT_ID", want.String()) // a deprecated alias still names it
	if got := publicProjectID(); got != want.String() {
		t.Fatalf("alias: %q", got)
	}

	clear()
	t.Setenv("ELITEA_AI_PROJECT_ID", "1")
	if got := publicProjectID(); got != "" {
		t.Fatalf("an old number names no project: %q", got)
	}
}
