package eliteacore

// Unit coverage for how the import and the markdown export treat a skill
// version an agent publish froze (#3714): it never becomes a version of its
// own in the target project.

import "testing"

func TestLiveSkillVersionsDropsTheFrozenCopy(t *testing.T) {
	versions := liveSkillVersions([]any{
		map[string]any{"name": "base", "instructions": "live"},
		map[string]any{"name": "frozen-1", "instructions": "published", frozenSkillVersionKey: true},
	})
	if len(versions) != 1 || versions[0].(map[string]any)["name"] != "base" {
		t.Fatalf("live versions = %v, want only base", versions)
	}
}

func TestLiveSkillVersionsMakesAFrozenOnlySkillItsBase(t *testing.T) {
	frozen := map[string]any{"name": "frozen-1", "instructions": "published", frozenSkillVersionKey: true}
	versions := liveSkillVersions([]any{frozen})
	if len(versions) != 1 {
		t.Fatalf("live versions = %v, want one", versions)
	}
	base := versions[0].(map[string]any)
	if base["name"] != "base" || base["instructions"] != "published" {
		t.Fatalf("base = %v, want the frozen text named base", base)
	}
	if _, marked := base[frozenSkillVersionKey]; marked {
		t.Fatalf("base still carries the frozen marker: %v", base)
	}
	if frozen["name"] != "frozen-1" {
		t.Fatalf("the document's own entry was changed: %v", frozen)
	}
}

func TestMarkdownSkillBlockNamesBaseForAFrozenCopy(t *testing.T) {
	blocks := skillBlocks(
		[]any{map[string]any{"import_uuid": "u-1", "version_name": "frozen-1"}},
		[]any{map[string]any{
			"import_uuid": "u-1", "name": "ship", "description": "d",
			"versions": []any{map[string]any{"name": "frozen-1", "instructions": "published", frozenSkillVersionKey: true}},
		}},
	)
	if len(blocks) != 1 {
		t.Fatalf("blocks = %v, want one", blocks)
	}
	block := blocks[0].(*orderedMap)
	if block.values["version"] != "base" || block.values["instructions"] != "published" {
		t.Fatalf("block = %v, want version base with the frozen text", block.values)
	}
}
