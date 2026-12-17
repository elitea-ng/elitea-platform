package run_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

const (
	regenWiki   = "acme--notes-service--main"
	regenOld    = "20261201T000000Z-00000001"
	regenNewest = "20261202T000000Z-00000002"
	regenCommit = "0123456789abcdef0123456789abcdef01234567"
)

func regenPage(version string) string {
	return regenWiki + "/versions/" + version + "/wiki_pages/core/store.md"
}

func regenManifest(version string) string {
	body, _ := json.Marshal(map[string]any{
		"schema_version":  3,
		"wiki_id":         regenWiki,
		"wiki_version_id": version,
		"commit_hash":     regenCommit,
		"plan_key":        regenWiki + "/versions/" + version + "/wiki_plan.json",
		"pages": []any{
			map[string]any{"key": regenPage(version), "kind": "page", "title": "Store", "page_id": "0#0",
				"status": "failed", "error": "the model timed out"},
		},
		"failed_pages": []any{map[string]any{"page_id": "0#0", "key": regenPage(version), "status": "failed"}},
	})
	return string(body)
}

func regenBucket() *fakeStore {
	return newStore(map[string]string{
		run.ManifestKey(regenWiki, regenOld):                       regenManifest(regenOld),
		run.ManifestKey(regenWiki, regenNewest):                    regenManifest(regenNewest),
		regenWiki + "/versions/" + regenNewest + "/wiki_plan.json": `{"wiki_title": "Notes"}`,
		regenWiki + "/repository_context.txt":                      "the overview",
	})
}

func regenArguments(pageKey, version string) map[string]any {
	return map[string]any{
		"llm_settings":    map[string]any{"api_key": "k", "project_id": "7"},
		"repo_config":     map[string]any{"repository": "acme/notes-service", "branch": "main"},
		"page_key":        pageKey,
		"wiki_version_id": version,
	}
}

// #3994 L7: the engine gets the version's plan, page id, commit and
// overview; the page lands with its manifest entry updated, after it.
func TestGeneratePageReadsTheVersionAndRecordsThePage(t *testing.T) {
	t.Parallel()
	store := regenBucket()
	var seen map[string]any
	engine := func(_ context.Context, arguments map[string]any, _ *spi.Context) (map[string]any, error) {
		seen = arguments
		return map[string]any{
			"success":   true,
			"artifacts": []any{map[string]any{"name": regenPage(regenNewest), "type": "text/markdown", "data": "# Store\n"}},
			"page":      map[string]any{"status": "ok", "suggested_questions": []any{"How are notes stored?"}},
		}, nil
	}
	tool := run.GeneratePage(transportFor(store), engine)
	result, err := tool(context.Background(), regenArguments(regenPage(regenNewest), regenNewest), spi.PlatformContext("test"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"page_id": "0#0", "commit_hash": regenCommit, "wiki_id": regenWiki,
		"plan": `{"wiki_title": "Notes"}`, "repository_context": "the overview",
	} {
		if seen[key] != want {
			t.Errorf("engine argument %s = %v, want %v", key, seen[key], want)
		}
	}
	list := result["artifacts"].([]any)
	if len(list) != 2 {
		t.Fatalf("artifacts %v", list)
	}
	manifest := list[1].(map[string]any)
	if manifest["name"] != run.ManifestKey(regenWiki, regenNewest) {
		t.Fatalf("the manifest must follow the page: %v", manifest["name"])
	}
	var patched map[string]any
	if err := json.Unmarshal([]byte(manifest["data"].(string)), &patched); err != nil {
		t.Fatal(err)
	}
	entry := patched["pages"].([]any)[0].(map[string]any)
	if entry["status"] != "ok" || entry["error"] != nil || entry["suggested_questions"].([]any)[0] != "How are notes stored?" {
		t.Errorf("entry %v", entry)
	}
	if failed := patched["failed_pages"].([]any); len(failed) != 0 {
		t.Errorf("failed_pages %v", failed)
	}
}

func TestGeneratePageRefusesAnOlderVersionAnotherWikiAndAnUnlistedPage(t *testing.T) {
	t.Parallel()
	engine := func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
		t.Error("the engine must not run")
		return nil, nil
	}
	for name, tc := range map[string]struct {
		pageKey, version string
		kind             spi.Kind
	}{
		"older version": {regenPage(regenOld), regenOld, spi.KindValue},
		"another wiki":  {"acme--other--main/versions/" + regenNewest + "/wiki_pages/a.md", regenNewest, spi.KindValue},
		"unlisted page": {regenWiki + "/versions/" + regenNewest + "/wiki_pages/none.md", regenNewest, spi.KindNotFound},
		"no version":    {regenPage(regenNewest), "", spi.KindValue},
	} {
		tool := run.GeneratePage(transportFor(regenBucket()), engine)
		_, err := tool(context.Background(), regenArguments(tc.pageKey, tc.version), spi.PlatformContext("test"))
		if spi.KindOf(err) != tc.kind {
			t.Errorf("%s: %v, want %s", name, err, tc.kind)
		}
	}
}

// A schema-1 manifest (the fixture runner's) lists keys under the wiki id.
func TestGeneratePageFindsAKeyListedUnderTheWikiID(t *testing.T) {
	t.Parallel()
	store := newStore(map[string]string{
		regenWiki + "/wiki_manifest_fixture-1.json": `{"wiki_version_id": "fixture-1", "pages": ["wiki_pages/a.md"]}`,
	})
	ran := false
	engine := func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
		ran = true
		return map[string]any{"success": true}, nil
	}
	tool := run.GeneratePage(transportFor(store), engine)
	if _, err := tool(context.Background(), regenArguments(regenWiki+"/wiki_pages/a.md", "fixture-1"), spi.PlatformContext("test")); err != nil || !ran {
		t.Fatalf("%v ran=%v", err, ran)
	}
}

func TestPatchManifestPageLeavesAKeyListAlone(t *testing.T) {
	t.Parallel()
	manifest := map[string]any{"pages": []any{"w/wiki_pages/a.md"}}
	if run.PatchManifestPage(manifest, "w/wiki_pages/a.md", map[string]any{"status": "ok"}) {
		t.Error("a key list has no entry to update")
	}
}

// The reader's code peek reads the structured lines; an agent reads the text.
func TestReadSourceComposesTextThenLines(t *testing.T) {
	t.Parallel()
	objects := run.ComposeResultObjects(run.ReadSourceTool, map[string]any{
		"success": true, "data": "src/a.py lines 1-2",
		"source": map[string]any{"path": "src/a.py", "lines": []any{"a", "b"}},
	})
	if len(objects) != 2 || objects[0].ObjectType != "message" || objects[1].ObjectType != "source_file" {
		t.Fatalf("%+v", objects)
	}
	var source map[string]any
	if err := json.Unmarshal([]byte(objects[1].Data), &source); err != nil || source["path"] != "src/a.py" {
		t.Errorf("%s %v", objects[1].Data, err)
	}
}

func transportFor(store *fakeStore) run.ArtifactClientFactory {
	return func(map[string]any) (run.ArtifactClient, error) { return store, nil }
}
