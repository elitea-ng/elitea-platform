package run

// Keeping the newest wiki versions (#3985).
//
// WHY VERSIONS NEED PRUNING NOW. Until #3985 every generation wrote its pages
// to the same `{wiki_id}/wiki_pages/…` keys, so a wiki held one set of pages
// however many times it was generated, and an older version's manifest opened
// the newest bodies. The engine now writes a run's pages under
// `{wiki_id}/versions/{wiki_version_id}/wiki_pages/…`, so each version keeps
// its own pages and the bucket grows with every run. The owner's decision is
// to keep the newest five.
//
// WHY HERE. The engine composes the objects; this host uploads them, and it
// is the only party that can see and change the bucket. So the prune runs
// after the upload, and only when EVERY object of the new version landed: a
// version that did not land completely must not cost the reader the older
// ones that did.
//
// WHAT A VERSION IS. A manifest `{wiki_id}/wiki_manifest_{id}.json`, and the
// folder `{wiki_id}/versions/{id}/` when the version has one. A version-2
// manifest (written before #3985) has no folder: its pages are the shared
// unversioned `{wiki_id}/wiki_pages/…` objects, which the newer version-2
// manifests still name, so pruning one removes the manifest only; the shared
// pages go with the wiki (delete_wiki). Version-2 manifests are pruned only
// once the wiki holds KeptWikiVersions version-3 versions: the first
// generations after the upgrade do not take a wiki's history from twenty
// versions down to five at once, and a wiki ends at five either way. A folder
// whose manifest is gone (an
// earlier prune that removed the manifest and then failed) is a version too,
// so the next prune finishes it.
//
// ORDER. A version id is `%Y%m%dT%H%M%SZ-{8 hex}` (compose.rs), so the
// greater id is the newer version. An id that does not have that shape (the
// fixture runners' `fixture-1`) counts as older than any stamped one. The
// version just uploaded is never pruned, whatever its id.
//
// HOW. The manifests go first, then the folders' objects, each in batches of
// at most MaxDeleteBatch keys (the artifact route's own cap): a reader that
// lists versions finds only complete ones, and a failure between the two
// leaves folders the next prune collects. A batch that fails stops the prune
// before the folders of a version whose manifest survived are touched.
// Failures are logged by the caller and never fail the generation.

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/artifacts"
)

// KeptWikiVersions is how many versions of one wiki are kept (owner decision,
// #3985). The engine states the same rule (compose.rs KEPT_VERSIONS).
const KeptWikiVersions = 5

// versionFolder is the folder every object of one version is under, below the
// wiki id.
const versionFolder = "versions/"

var (
	ownManifest  = regexp.MustCompile(`^wiki_manifest_(.+)\.json$`)
	stampedID    = regexp.MustCompile(`^\d{8}T\d{6}Z-`)
	wikiFolderID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)
)

// wikiVersion is what one version holds in the bucket.
type wikiVersion struct {
	manifests []string
	objects   []string
}

// wikiVersions groups a listing of `{wikiID}/` by version id.
func wikiVersions(wikiID string, objects []artifacts.Object) map[string]*wikiVersion {
	prefix := wikiID + "/"
	versions := map[string]*wikiVersion{}
	at := func(id string) *wikiVersion {
		if versions[id] == nil {
			versions[id] = &wikiVersion{}
		}
		return versions[id]
	}
	for _, o := range objects {
		rest, ok := strings.CutPrefix(o.Key, prefix)
		if !ok {
			continue
		}
		if m := ownManifest.FindStringSubmatch(rest); m != nil && !strings.Contains(rest, "/") {
			at(m[1]).manifests = append(at(m[1]).manifests, o.Key)
			continue
		}
		inFolder, ok := strings.CutPrefix(rest, versionFolder)
		if !ok {
			continue
		}
		id, _, nested := strings.Cut(inFolder, "/")
		if !nested || !wikiFolderID.MatchString(id) {
			continue
		}
		at(id).objects = append(at(id).objects, o.Key)
	}
	return versions
}

// newer reports whether version id a is newer than b.
func newer(a, b string) bool {
	stampedA, stampedB := stampedID.MatchString(a), stampedID.MatchString(b)
	if stampedA != stampedB {
		return stampedA
	}
	return a > b
}

// VersionsToPrune is which of ids go. Of the versioned ids, everything but
// current and the newest keep-1 others. The legacy (version-2) ids go only
// when keep versioned versions remain; until then they are all kept. The
// result is deterministic for any input, newest first within each kind.
func VersionsToPrune(ids []string, legacy map[string]bool, current string, keep int) []string {
	var others, old []string
	seen := map[string]bool{current: true}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if legacy[id] {
			old = append(old, id)
		} else {
			others = append(others, id)
		}
	}
	byAge := func(list []string) {
		sort.Slice(list, func(i, j int) bool { return newer(list[i], list[j]) })
	}
	byAge(others)
	byAge(old)
	kept := max(keep-1, 0)
	var pruned []string
	if len(others) > kept {
		pruned = append(pruned, others[kept:]...)
	}
	if min(len(others), kept)+1 >= keep {
		pruned = append(pruned, old...)
	}
	return pruned
}

// MaxDeleteBatch is the most keys one batch delete names: the artifact
// route refuses a larger batch.
const MaxDeleteBatch = 1000

// DeleteInBatches deletes keys in batches of at most MaxDeleteBatch, in order,
// and stops at the first batch that errors. It answers what was deleted and
// which keys failed across every batch it sent.
func DeleteInBatches(ctx context.Context, store artifacts.Store, bucket string, keys []string) ([]string, []artifacts.Failure, error) {
	var deleted []string
	var failed []artifacts.Failure
	for start := 0; start < len(keys); start += MaxDeleteBatch {
		batch := keys[start:min(start+MaxDeleteBatch, len(keys))]
		gone, refused, err := store.DeleteBatch(ctx, bucket, batch)
		deleted = append(deleted, gone...)
		failed = append(failed, refused...)
		if err != nil {
			return deleted, failed, err
		}
	}
	return deleted, failed, nil
}

// PruneWikiVersions removes the versions of wikiID beyond the newest
// KeptWikiVersions, never current, and answers how many it removed. An error
// means older versions may remain; the version just written is untouched.
func PruneWikiVersions(ctx context.Context, store artifacts.Store, bucket, wikiID, current string) (int, error) {
	if wikiID == "" || current == "" {
		return 0, nil
	}
	listed, err := store.List(ctx, bucket, wikiID+"/")
	if err != nil {
		return 0, fmt.Errorf("listing the wiki's versions: %w", err)
	}
	versions := wikiVersions(wikiID, listed)
	ids := make([]string, 0, len(versions))
	legacy := map[string]bool{}
	for id, v := range versions {
		ids = append(ids, id)
		// A manifest with no version folder is a version-2 one: its pages are
		// the shared unversioned objects.
		legacy[id] = id != current && len(v.objects) == 0
	}
	pruned := VersionsToPrune(ids, legacy, current, KeptWikiVersions)
	if len(pruned) == 0 {
		return 0, nil
	}
	var manifests, folders []string
	for _, id := range pruned {
		manifests = append(manifests, versions[id].manifests...)
		folders = append(folders, versions[id].objects...)
	}
	for _, batch := range [][]string{manifests, folders} {
		if len(batch) == 0 {
			continue
		}
		_, failed, err := DeleteInBatches(ctx, store, bucket, batch)
		if err != nil {
			return 0, fmt.Errorf("deleting %d objects of older versions: %w", len(batch), err)
		}
		if len(failed) > 0 {
			keys := make([]string, 0, len(failed))
			for _, f := range failed {
				keys = append(keys, f.Key)
			}
			return 0, fmt.Errorf("%d objects of older versions remain: %s", len(failed), strings.Join(keys, ", "))
		}
	}
	return len(pruned), nil
}
