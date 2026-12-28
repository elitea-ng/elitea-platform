package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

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
		"llm_settings":    map[string]any{"api_key": "k", "project_id": "00000000-0000-0000-0000-000000000007"},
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
	tool := run.GeneratePage(transportFor(store), engine, spi.NewLocalLocker().LockKey)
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
	// The page landed first, then the manifest; neither is left for the
	// runner's own upload.
	if got := store.uploaded; len(got) != 2 || got[0] != regenPage(regenNewest) || got[1] != run.ManifestKey(regenWiki, regenNewest) {
		t.Fatalf("uploaded %v", got)
	}
	for _, raw := range result["artifacts"].([]any) {
		if raw.(map[string]any)["_uploaded_directly"] != true {
			t.Errorf("not marked uploaded: %v", raw)
		}
	}
	var patched map[string]any
	if err := json.Unmarshal([]byte(store.objects[run.ManifestKey(regenWiki, regenNewest)]), &patched); err != nil {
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

// slowStore widens the read-modify-write window of a manifest update, so
// two unserialised writers would overwrite each other's entry.
type slowStore struct{ *fakeStore }

func (s slowStore) Download(ctx context.Context, bucket, key string) ([]byte, error) {
	body, err := s.fakeStore.Download(ctx, bucket, key)
	time.Sleep(30 * time.Millisecond)
	return body, err
}

// #3994 L7: two pages of one wiki regenerated at once both land in the
// manifest; the update holds the wiki's manifest key.
func TestTwoConcurrentPageRegenerationsBothReachTheManifest(t *testing.T) {
	t.Parallel()
	second := regenWiki + "/versions/" + regenNewest + "/wiki_pages/core/auth.md"
	manifest, _ := json.Marshal(map[string]any{
		"schema_version": 3, "wiki_id": regenWiki, "wiki_version_id": regenNewest, "commit_hash": regenCommit,
		"pages": []any{
			map[string]any{"key": regenPage(regenNewest), "page_id": "0#0", "status": "failed", "error": "e1"},
			map[string]any{"key": second, "page_id": "0#1", "status": "failed", "error": "e2"},
		},
	})
	store := slowStore{newStore(map[string]string{run.ManifestKey(regenWiki, regenNewest): string(manifest)})}
	transport := func(map[string]any) (run.ArtifactClient, error) { return store, nil }
	engine := func(_ context.Context, arguments map[string]any, _ *spi.Context) (map[string]any, error) {
		key := arguments["page_key"].(string)
		return map[string]any{
			"success":   true,
			"artifacts": []any{map[string]any{"name": key, "type": "text/markdown", "data": "# new\n"}},
			"page":      map[string]any{"status": "ok"},
		}, nil
	}
	tool := run.GeneratePage(transport, engine, spi.NewLocalLocker().LockKey)
	var wg sync.WaitGroup
	for _, key := range []string{regenPage(regenNewest), second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := tool(context.Background(), regenArguments(key, regenNewest), spi.PlatformContext("test")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var patched map[string]any
	if err := json.Unmarshal([]byte(store.objects[run.ManifestKey(regenWiki, regenNewest)]), &patched); err != nil {
		t.Fatal(err)
	}
	for _, raw := range patched["pages"].([]any) {
		if entry := raw.(map[string]any); entry["status"] != "ok" || entry["error"] != nil {
			t.Errorf("an entry lost its update: %v", entry)
		}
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
		tool := run.GeneratePage(transportFor(regenBucket()), engine, spi.NewLocalLocker().LockKey)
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
	tool := run.GeneratePage(transportFor(store), engine, spi.NewLocalLocker().LockKey)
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

// A plan the manifest names and the bucket cannot give is a failure of its
// own, not "this version keeps no plan".
func TestGeneratePageReportsAnUnreadablePlan(t *testing.T) {
	t.Parallel()
	store := regenBucket()
	delete(store.objects, regenWiki+"/versions/"+regenNewest+"/wiki_plan.json")
	engine := func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
		t.Error("the engine must not run")
		return nil, nil
	}
	tool := run.GeneratePage(transportFor(store), engine, spi.NewLocalLocker().LockKey)
	_, err := tool(context.Background(), regenArguments(regenPage(regenNewest), regenNewest), spi.PlatformContext("test"))
	if spi.KindOf(err) != spi.KindRuntime || !strings.Contains(err.Error(), "plan") {
		t.Fatalf("%v", err)
	}
}

// failingUploads refuses every upload: the page cannot be saved.
type failingUploads struct{ *fakeStore }

func (failingUploads) Upload(context.Context, string, string, []byte) error {
	return errors.New("bucket unavailable")
}

func TestGeneratePageSaysTheIndexIsAheadWhenThePageCannotBeSaved(t *testing.T) {
	t.Parallel()
	store := failingUploads{regenBucket()}
	engine := func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
		return map[string]any{
			"success":   true,
			"artifacts": []any{map[string]any{"name": regenPage(regenNewest), "type": "text/markdown", "data": "# x\n"}},
			"page":      map[string]any{"status": "ok"},
		}, nil
	}
	transport := func(map[string]any) (run.ArtifactClient, error) { return store, nil }
	result, err := run.GeneratePage(transport, engine, spi.NewLocalLocker().LockKey)(
		context.Background(), regenArguments(regenPage(regenNewest), regenNewest), spi.PlatformContext("test"))
	if err != nil {
		t.Fatal(err)
	}
	if result["success"] != false || !strings.Contains(str(result["error"]), "Regenerate the page again") {
		t.Fatalf("%v", result)
	}
}

// #3994: read_source and generate_page clone the repository, so they keep
// the clone-destination allowlist check: neither is an index read.
func TestReadSourceAndGeneratePageAreNotIndexReads(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{run.ReadSourceTool, run.GeneratePageTool} {
		if run.IndexReadTools[tool] {
			t.Errorf("%s skips the clone allowlist", tool)
		}
	}
}
