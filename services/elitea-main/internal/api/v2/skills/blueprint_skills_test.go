package skills_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
)

// Every SKILL.md under the repository's blueprints/skills/ (issue 3865)
// imports through the parser of Skills > Import, as it is: the spec name is
// the folder's name, and the body is the instructions. A malformed header
// fails here, not on an installation.
func TestBlueprintSkillsImport(t *testing.T) {
	root := repositoryRoot(t)
	files, err := filepath.Glob(filepath.Join(root, "blueprints", "skills", "*", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no blueprints/skills/*/SKILL.md: this test cannot pass over an empty tree")
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := handler.ParseAndValidateSkillMarkdown(string(raw))
		if err != nil {
			t.Errorf("%s: import refuses it: %v", file, err)
			continue
		}
		if want := filepath.Base(filepath.Dir(file)); doc.Name != want {
			t.Errorf("%s: name %q, want the folder's name %q", file, doc.Name, want)
		}
		if len(doc.UnusedKeys) > 0 {
			t.Errorf("%s: header keys the platform does not use: %v", file, doc.UnusedKeys)
		}
		if !strings.HasPrefix(strings.TrimSpace(doc.Body), "# ") {
			t.Errorf("%s: the instructions must start with a heading", file)
		}
	}
}

// repositoryRoot walks up from the package to the folder holding go.work.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.work above the package: cannot find the repository's blueprints/")
		}
		dir = parent
	}
}
