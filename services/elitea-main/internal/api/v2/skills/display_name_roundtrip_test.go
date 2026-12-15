package skills_test

import (
	"net/http"
	"strings"
	"testing"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
)

func exportSkill(name string) handler.Skill {
	return handler.Skill{
		Name:        name,
		Description: "Reviews things",
		VersionDetails: &handler.SkillVersion{
			Name:         "base",
			Instructions: "Be thorough.",
		},
	}
}

// #3775: a name that is not a spec name exports as its slug with the display
// name in metadata.display_name, and imports back with the display name.
func TestSkillExport_DisplayNameRoundTrip(t *testing.T) {
	for _, name := range []string{
		"My Review Helper (v2)",
		"Claude Helper",
		"???",
		"Überprüfung",
		strings.TrimSpace(strings.Repeat("Long Name ", 10)),
	} {
		exported, err := handler.ComposeExportSkillMD(exportSkill(name))
		if err != nil {
			t.Fatalf("%q: export: %v", name, err)
		}
		doc, err := handler.ParseAndValidateSkillMarkdown(exported)
		if err != nil {
			t.Fatalf("%q: import of own export: %v\n%s", name, err, exported)
		}
		if doc.Name != strings.TrimSpace(name) {
			t.Errorf("%q: imported name = %q", name, doc.Name)
		}
		if _, leaked := doc.Frontmatter["metadata"]; leaked {
			t.Errorf("%q: display_name leaked into frontmatter: %v", name, doc.Frontmatter)
		}
		again, _ := handler.ComposeExportSkillMD(exportSkill(doc.Name))
		if again != exported {
			t.Errorf("%q: export is not stable", name)
		}
	}
	exported, _ := handler.ComposeExportSkillMD(exportSkill("My Review Helper (v2)"))
	if !strings.Contains(exported, "name: my-review-helper-v2\n") || !strings.Contains(exported, "display_name: My Review Helper (v2)") {
		t.Errorf("unexpected header:\n%s", exported)
	}
}

// A valid slug name exports unchanged, with no display name added.
func TestSkillExport_ValidNameHasNoDisplayName(t *testing.T) {
	exported, err := handler.ComposeExportSkillMD(exportSkill("code-review"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(exported, "name: code-review\n") || strings.Contains(exported, "display_name") || strings.Contains(exported, "metadata") {
		t.Errorf("unexpected header:\n%s", exported)
	}
}

// A stale display_name in stored metadata never survives an export.
func TestSkillExport_DropsStoredDisplayName(t *testing.T) {
	sk := exportSkill("code-review")
	sk.VersionDetails.Frontmatter = map[string]any{"metadata": map[string]any{"display_name": "Old", "owner": "me"}}
	exported, _ := handler.ComposeExportSkillMD(sk)
	if strings.Contains(exported, "Old") || !strings.Contains(exported, "owner: me") {
		t.Errorf("unexpected header:\n%s", exported)
	}
}

func TestSkillImport_RejectsBadDisplayName(t *testing.T) {
	md := "---\nname: ok\ndescription: d\nmetadata:\n  display_name: " + strings.Repeat("x", 200) + "\n---\n\nbody"
	if _, err := handler.ParseAndValidateSkillMarkdown(md); err == nil {
		t.Error("want an error for a 200-character display name")
	}
	md = "---\nname: ok\ndescription: d\nmetadata:\n  display_name: |\n    line1\n    line2\n---\n\nbody"
	if _, err := handler.ParseAndValidateSkillMarkdown(md); err == nil {
		t.Error("want an error for a display name with a newline")
	}
	md = "---\nname: Not A Slug\ndescription: d\nmetadata:\n  display_name: Fine\n---\n\nbody"
	if _, err := handler.ParseAndValidateSkillMarkdown(md); err == nil {
		t.Error("want the header name still checked as a spec name")
	}
}

// The instructions-header lift restores the display name the same way.
func TestSkillCreate_HeaderRestoresDisplayName(t *testing.T) {
	repo := &mockSkillRepo{}
	header := "---\nname: my-review-helper-v2\ndescription: Reviews\nmetadata:\n  display_name: My Review Helper (v2)\n---\n\nbody"
	rec := serveJSON(t, repo, http.MethodPost, "/api/v2/projects/proj-1/skills/", map[string]any{
		"name":     "",
		"versions": []map[string]any{{"name": "base", "instructions": header, "tags": []string{}}},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if got := repo.skills[0].Name; got != "My Review Helper (v2)" {
		t.Errorf("name = %q", got)
	}
	if vd := repo.skills[0].VersionDetails; vd != nil {
		if _, leaked := vd.Frontmatter["metadata"]; leaked {
			t.Errorf("display_name leaked into frontmatter: %v", vd.Frontmatter)
		}
	}
}
