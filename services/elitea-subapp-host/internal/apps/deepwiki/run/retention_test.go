package run_test

// Real wiki versions (#3985): the host keeps the newest five, reads a
// version-3 manifest wherever it read a version-2 one, and delete_wiki takes
// every version with the wiki.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

const versionedWiki = "acme--notes-service--main"

// stamp is the n-th version id, in generation order.
func stamp(n int) string {
	return fmt.Sprintf("2026120%dT000000Z-0000000%d", n, n)
}

// v3Manifest is a version-3 manifest of version id with one page.
func v3Manifest(id string) string {
	body, _ := json.Marshal(map[string]any{
		"schema_version":  3,
		"wiki_id":         versionedWiki,
		"wiki_version_id": id,
		"pages": []any{map[string]any{
			"key": versionedWiki + "/versions/" + id + "/wiki_pages/overview/intro.md", "kind": "page",
			"title": "Intro", "section": "overview", "section_title": "Overview", "order": 1,
			"status": "ok", "key_files": []any{},
		}},
		"sections":     []any{map[string]any{"section": "overview", "title": "Overview", "order": 0}},
		"failed_pages": []any{},
	})
	return string(body)
}

// versionedBucket holds versions 1..n of the wiki in the version-3 layout,
// two older version-2 manifests sharing the unversioned pages, an analysis
// file and a neighbouring wiki.
func versionedBucket(n int) *fakeStore {
	objects := map[string]string{
		versionedWiki + "/wiki_manifest_20251101T000000Z-aaaaaaaa.json":  `{"pages": []}`,
		versionedWiki + "/wiki_manifest_20251102T000000Z-bbbbbbbb.json":  `{"pages": []}`,
		versionedWiki + "/wiki_pages/overview/intro.md":                  "# shared v2 page",
		versionedWiki + "/analysis/wiki_structure_20251102_000000.json":  "{}",
		"acme--other--main/wiki_manifest_20251101T000000Z-cccccccc.json": "{}",
	}
	for i := 1; i <= n; i++ {
		id := stamp(i)
		objects[run.ManifestKey(versionedWiki, id)] = v3Manifest(id)
		objects[versionedWiki+"/versions/"+id+"/wiki_pages/README.md"] = "# README " + id
		objects[versionedWiki+"/versions/"+id+"/wiki_pages/overview/intro.md"] = "# Intro " + id
	}
	return newStore(objects)
}

func manifestsOf(store *fakeStore, wikiID string) []string {
	var keys []string
	for key := range store.objects {
		if strings.HasPrefix(key, wikiID+"/wiki_manifest_") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func TestVersionsToPruneKeepsTheNewestFiveAndNeverTheCurrentOne(t *testing.T) {
	ids := []string{stamp(1), stamp(2), stamp(3), stamp(4), stamp(5), stamp(6), "fixture-1"}
	if got, want := run.VersionsToPrune(ids, nil, stamp(6), 5), []string{stamp(1), "fixture-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pruned %v, want %v (an unstamped id counts as the oldest)", got, want)
	}
	// The version just written is kept even when its id is not the newest.
	got := run.VersionsToPrune([]string{stamp(1), stamp(2), stamp(3), stamp(4), stamp(5), stamp(6)}, nil, stamp(1), 5)
	if want := []string{stamp(2)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pruned %v, want %v", got, want)
	}
	if got := run.VersionsToPrune([]string{stamp(1), stamp(2)}, nil, stamp(2), 5); got != nil {
		t.Fatalf("pruned %v from two versions", got)
	}
}

// Version-2 manifests are kept until the wiki has five version-3 versions:
// the first generations after the upgrade do not cut its history at once.
func TestVersion2ManifestsGoOnlyOnceFiveVersion3VersionsExist(t *testing.T) {
	legacy := map[string]bool{"20251101T000000Z-aaaaaaaa": true, "20251102T000000Z-bbbbbbbb": true}
	old := []string{"20251101T000000Z-aaaaaaaa", "20251102T000000Z-bbbbbbbb"}
	if got := run.VersionsToPrune(append([]string{stamp(1), stamp(2), stamp(3)}, old...), legacy, stamp(3), 5); got != nil {
		t.Fatalf("three version-3 versions pruned %v", got)
	}
	got := run.VersionsToPrune(append([]string{stamp(1), stamp(2), stamp(3), stamp(4), stamp(5)}, old...), legacy, stamp(5), 5)
	if want := []string{"20251102T000000Z-bbbbbbbb", "20251101T000000Z-aaaaaaaa"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pruned %v, want %v", got, want)
	}
	// The first generation after the upgrade, over a wiki with many v2 versions.
	store := versionedBucket(0)
	for i := 1; i <= 9; i++ {
		store.objects[fmt.Sprintf("%s/wiki_manifest_2025090%dT000000Z-0000000%d.json", versionedWiki, i, i)] = `{"pages": []}`
	}
	body, err := invoke(t, generationRunner(store, stamp(1)), "generate_wiki",
		githubRequest("Document the notes service", map[string]any{"llm_settings": transport}))
	if err != nil || body["status"] != "Completed" {
		t.Fatalf("%v / %v", err, body)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the first version-3 generation pruned %v", store.deleted)
	}
}

// A wiki whose prune names more keys than one batch takes is pruned in
// several batches of at most MaxDeleteBatch.
func TestALargePruneIsBatched(t *testing.T) {
	store := versionedBucket(6)
	for i := 0; i < run.MaxDeleteBatch+5; i++ {
		store.objects[fmt.Sprintf("%s/versions/%s/wiki_pages/s/p%04d.md", versionedWiki, stamp(1), i)] = "x"
	}
	if _, err := run.PruneWikiVersions(context.Background(), store, run.DefaultBucket, versionedWiki, stamp(6)); err != nil {
		t.Fatal(err)
	}
	if store.largestBatch > run.MaxDeleteBatch {
		t.Fatalf("a batch named %d keys", store.largestBatch)
	}
	for key := range store.objects {
		if strings.Contains(key, "/versions/"+stamp(1)+"/") {
			t.Fatalf("%s survived", key)
		}
	}
}

// A sixth version prunes the oldest: its manifest and its folder go, five
// remain. Version-2 manifests are versions too (the oldest ones), and the
// unversioned pages they share are left for delete_wiki.
func TestASixthVersionPrunesTheOldest(t *testing.T) {
	store := versionedBucket(6)
	pruned, err := run.PruneWikiVersions(context.Background(), store, run.DefaultBucket, versionedWiki, stamp(6))
	if err != nil || pruned != 3 {
		t.Fatalf("pruned %d, err %v", pruned, err)
	}
	want := []string{
		run.ManifestKey(versionedWiki, stamp(2)), run.ManifestKey(versionedWiki, stamp(3)),
		run.ManifestKey(versionedWiki, stamp(4)), run.ManifestKey(versionedWiki, stamp(5)),
		run.ManifestKey(versionedWiki, stamp(6)),
	}
	if got := manifestsOf(store, versionedWiki); !reflect.DeepEqual(got, want) {
		t.Fatalf("manifests %v\nwant %v", got, want)
	}
	for key := range store.objects {
		if strings.Contains(key, "/versions/"+stamp(1)+"/") {
			t.Errorf("a page of the pruned version survived: %s", key)
		}
	}
	for _, kept := range []string{
		versionedWiki + "/versions/" + stamp(2) + "/wiki_pages/overview/intro.md",
		versionedWiki + "/wiki_pages/overview/intro.md",
		versionedWiki + "/analysis/wiki_structure_20251102_000000.json",
		"acme--other--main/wiki_manifest_20251101T000000Z-cccccccc.json",
	} {
		if _, ok := store.objects[kept]; !ok {
			t.Errorf("%s was deleted", kept)
		}
	}
	// The manifests went first, in their own batch.
	if !strings.Contains(store.deleted[0], "/wiki_manifest_") {
		t.Errorf("deleted %v: the manifests must go before the pages", store.deleted)
	}
}

// A folder whose manifest an earlier, interrupted prune already removed is
// collected by the next one.
func TestAnOrphanedVersionFolderIsCollected(t *testing.T) {
	store := versionedBucket(6)
	delete(store.objects, run.ManifestKey(versionedWiki, stamp(1)))
	delete(store.objects, versionedWiki+"/wiki_manifest_20251101T000000Z-aaaaaaaa.json")
	delete(store.objects, versionedWiki+"/wiki_manifest_20251102T000000Z-bbbbbbbb.json")
	if _, err := run.PruneWikiVersions(context.Background(), store, run.DefaultBucket, versionedWiki, stamp(6)); err != nil {
		t.Fatal(err)
	}
	for key := range store.objects {
		if strings.Contains(key, "/versions/"+stamp(1)+"/") {
			t.Errorf("the orphaned folder survived: %s", key)
		}
	}
}

func TestAPruneThatFailsSaysWhichKeysRemain(t *testing.T) {
	store := versionedBucket(6)
	survivor := run.ManifestKey(versionedWiki, stamp(1))
	store.undeletable[survivor] = true
	_, err := run.PruneWikiVersions(context.Background(), store, run.DefaultBucket, versionedWiki, stamp(6))
	if err == nil || !strings.Contains(err.Error(), survivor) {
		t.Fatalf("err %v", err)
	}
}

// generateResult is an engine generate_wiki result for version id: the
// manifest and its two pages, in the version-3 layout.
func generateResult(id string) map[string]any {
	return map[string]any{
		"success": true,
		"result":  "Wiki generated",
		"wiki_id": versionedWiki,
		"artifacts": []any{
			map[string]any{"name": versionedWiki + "/versions/" + id + "/wiki_pages/README.md", "type": "text/markdown", "data": "# README"},
			map[string]any{"name": versionedWiki + "/versions/" + id + "/wiki_pages/overview/intro.md", "type": "text/markdown", "data": "# Intro " + id},
			map[string]any{"name": run.ManifestKey(versionedWiki, id), "type": "application/json", "data": v3Manifest(id)},
		},
	}
}

func generationRunner(store run.ArtifactClient, id string) *run.Runner {
	return &run.Runner{
		Tools: map[string]run.Tool{"generate_wiki": func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
			return generateResult(id), nil
		}},
		Egress:    spi.ParseEgressPolicy("github.com"),
		Artifacts: func(map[string]any) (run.ArtifactClient, error) { return store, nil },
	}
}

// The upload prunes: a generation over five versions leaves five, the new
// one among them, and an older version still reads its own page.
func TestAGenerationKeepsTheNewestFiveVersions(t *testing.T) {
	store := versionedBucket(5)
	body, err := invoke(t, generationRunner(store, stamp(6)), "generate_wiki",
		githubRequest("Document the notes service", map[string]any{"llm_settings": transport}))
	if err != nil || body["status"] != "Completed" {
		t.Fatalf("%v / %v", err, body)
	}
	manifests := manifestsOf(store, versionedWiki)
	if len(manifests) != 5 || manifests[4] != run.ManifestKey(versionedWiki, stamp(6)) {
		t.Fatalf("manifests %v", manifests)
	}
	if store.objects[versionedWiki+"/versions/"+stamp(2)+"/wiki_pages/overview/intro.md"] != "# Intro "+stamp(2) {
		t.Fatal("an older version lost its own page body")
	}
}

// A prune failure does not fail the generation: the new version landed.
func TestAPruneFailureDoesNotFailTheGeneration(t *testing.T) {
	store := versionedBucket(6)
	store.undeletable[run.ManifestKey(versionedWiki, stamp(1))] = true
	body, err := invoke(t, generationRunner(store, stamp(7)), "generate_wiki",
		githubRequest("Document the notes service", map[string]any{"llm_settings": transport}))
	if err != nil || body["status"] != "Completed" {
		t.Fatalf("a prune failure failed the generation: %v / %v", err, body)
	}
	if _, ok := store.objects[run.ManifestKey(versionedWiki, stamp(7))]; !ok {
		t.Fatal("the new version is missing")
	}
}

// uploadFailingStore refuses one key, as a bucket that is full would.
type uploadFailingStore struct {
	*fakeStore
	refuse string
}

func (s uploadFailingStore) Upload(ctx context.Context, bucket, name string, data []byte) error {
	if name == s.refuse {
		return errors.New("quota exceeded")
	}
	return s.fakeStore.Upload(ctx, bucket, name, data)
}

// A version that did not land completely prunes nothing: the reader keeps
// every older version that did.
func TestAnIncompleteUploadPrunesNothing(t *testing.T) {
	store := versionedBucket(5)
	failing := uploadFailingStore{fakeStore: store, refuse: versionedWiki + "/versions/" + stamp(6) + "/wiki_pages/README.md"}
	body, err := invoke(t, generationRunner(failing, stamp(6)), "generate_wiki",
		githubRequest("Document the notes service", map[string]any{"llm_settings": transport}))
	if err != nil || body["status"] != "Completed" {
		t.Fatalf("%v / %v", err, body)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("an incomplete upload pruned %v", store.deleted)
	}
}

// delete_wiki removes every version: the manifests, every version folder and
// the version-2 pages.
func TestDeleteWikiRemovesEveryVersion(t *testing.T) {
	store := versionedBucket(3)
	runner := wikiRunner(store, run.WikiQueryDeps{})
	if gotType, _ := answer(t, runner, "delete_wiki", map[string]any{"wiki_id": versionedWiki}); gotType != "message" {
		t.Fatalf("object_type %q", gotType)
	}
	for key := range store.objects {
		if strings.HasPrefix(key, versionedWiki+"/") {
			t.Errorf("%s survived the delete", key)
		}
	}
	if _, ok := store.objects["acme--other--main/wiki_manifest_20251101T000000Z-cccccccc.json"]; !ok {
		t.Error("a neighbouring wiki was deleted")
	}
}

// A selection made in a version-3 wiki names versioned keys, and resolves
// against that version's manifest (objects in pages[]).
func TestContextPathsReadAVersion3Manifest(t *testing.T) {
	store := versionedBucket(2)
	older := versionedWiki + "/versions/" + stamp(1) + "/wiki_pages/overview/intro.md"
	params := run.Params{
		"question":     "What is it?",
		"llm_settings": map[string]any{"api_base": "https://elitea.example/llm/v1", "api_key": "k"},
		"code_toolkit": map[string]any{
			"github_configuration": map[string]any{},
			"repository":           "acme/notes-service",
			"active_branch":        "main",
		},
		run.ContextPathsParam:   []any{older},
		run.ContextVersionParam: stamp(1),
	}
	transport := func(map[string]any) (run.ArtifactClient, error) { return store, nil }
	resolved, err := run.ApplyContextPaths(context.Background(), "ask", params, transport)
	if err != nil {
		t.Fatal(err)
	}
	// The OLDER version's body, not the newer one's.
	if question, _ := resolved["question"].(string); !strings.Contains(question, "# Intro "+stamp(1)) {
		t.Fatalf("the older version's page was not prepended: %q", question)
	}
	// A page of another version is not part of this one.
	params[run.ContextPathsParam] = []any{versionedWiki + "/versions/" + stamp(2) + "/wiki_pages/overview/intro.md"}
	if _, err := run.ApplyContextPaths(context.Background(), "ask", params, transport); err == nil ||
		!strings.Contains(err.Error(), "not part of wiki") {
		t.Fatalf("a page of another version was attached: %v", err)
	}
}

func TestManifestPageKeyReadsBothVersions(t *testing.T) {
	for raw, want := range map[string]string{
		`"w/wiki_pages/a.md"`: "w/wiki_pages/a.md",
		`{"key": "w/versions/v/wiki_pages/a.md", "title": "A"}`: "w/versions/v/wiki_pages/a.md",
		`42`: "",
	} {
		if got := run.ManifestPageKey(json.RawMessage(raw)); got != want {
			t.Errorf("%s: got %q, want %q", raw, got, want)
		}
	}
}
