package skillpublish

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// TestCopyMetaCarriesOnlyThePresentationKeys: the meta of a copy goes to the
// public Catalog. A version from an import can hold any key, so a key that is
// not on the allow list stays in its project.
func TestCopyMetaCarriesOnlyThePresentationKeys(t *testing.T) {
	icon := map[string]any{"name": "logo", "url": "/media/logo.png"}
	source := map[string]any{
		"icon_meta":       icon,
		"import_uuid":     "private-import-id",
		"internal_note":   "do not publish",
		"source_skill_id": "from-another-copy",
	}
	got := copyMeta(source, map[string]any{"published_by": "user-1"})
	want := map[string]any{"icon_meta": icon, "published_by": "user-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("copyMeta = %v, want %v", got, want)
	}
}

// TestContentPinCoversEverythingTheGateJudged: the pin changes with the
// manifest, the front matter and the run settings, and not with the order of
// the rows.
func TestContentPinCoversEverythingTheGateJudged(t *testing.T) {
	base := repos.SkillVersionContent{
		Frontmatter: []byte(`{"license":"MIT"}`),
		RunSettings: []byte(`{"ignore_project_context":true}`),
		Files:       []skills.SkillFileEntry{{Path: "a.md", SHA256: "aa"}, {Path: "b.md", SHA256: "bb"}},
	}
	pin := contentPin(base)

	reordered := base
	reordered.Files = []skills.SkillFileEntry{base.Files[1], base.Files[0]}
	if contentPin(reordered) != pin {
		t.Error("the pin depends on the order of the rows")
	}
	changes := map[string]func(c *repos.SkillVersionContent){
		"a file hash": func(c *repos.SkillVersionContent) {
			c.Files = []skills.SkillFileEntry{{Path: "a.md", SHA256: "xx"}, base.Files[1]}
		},
		"a file path": func(c *repos.SkillVersionContent) {
			c.Files = []skills.SkillFileEntry{{Path: "c.md", SHA256: "aa"}, base.Files[1]}
		},
		"a file added": func(c *repos.SkillVersionContent) {
			c.Files = append(append([]skills.SkillFileEntry{}, base.Files...), skills.SkillFileEntry{Path: "d.md", SHA256: "dd"})
		},
		"front matter": func(c *repos.SkillVersionContent) { c.Frontmatter = []byte(`{"license":"GPL"}`) },
		"run settings": func(c *repos.SkillVersionContent) { c.RunSettings = []byte(`{"ignore_project_context":false}`) },
	}
	for name, change := range changes {
		changed := base
		change(&changed)
		if contentPin(changed) == pin {
			t.Errorf("the pin does not change with %s", name)
		}
	}
}
