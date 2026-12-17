package run

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// One page of a wiki written again (#3994 L7) and one file read at the
// wiki's commit (#3994 L1). Both are engine tools; generate_page needs the
// version it rewrites a page of, which only this host can read (the bucket
// is reached through the invocation's callback grant), so it is wrapped
// here: the version is read before the engine runs, and the page's manifest
// entry is updated after.
const (
	ReadSourceTool   = "read_source"
	GeneratePageTool = "generate_page"
)

// repositoryContextName is where a generation uploads its overview
// (ComposeResultObjects), which the page prompt reads.
const repositoryContextName = "repository_context.txt"

// GeneratePage wraps the engine's generate_page.
//
// Before: the page key names the wiki (its first path segment), which must
// be the toolkit's own; the version must be the wiki's NEWEST (an older
// version is history, and a page written into it would mix two runs); the
// page must be listed in that version's manifest. Its planner id, the
// version's plan (`plan_key`), its commit and the repository overview are
// handed to the engine.
//
// After: the page is uploaded, then, holding the wiki's manifest key for
// the fleet (landPage), the manifest is read again and only this page's
// entry is updated — its status, its error removed, its suggested questions
// — and the page leaves `failed_pages`. A manifest that lists keys only
// (schema 1 and 2) has no entry to update and is left alone.
func GeneratePage(transport ArtifactClientFactory, engine Tool, lock KeyLock) Tool {
	return func(ctx context.Context, arguments map[string]any, tc *spi.Context) (map[string]any, error) {
		if engine == nil || lock == nil {
			return nil, spi.Failf(spi.KindRuntime, "this host has no engine to regenerate a page with")
		}
		store, why := artifactStore(transport, arguments)
		if store == nil {
			return nil, spi.Failf(spi.KindRuntime, "a page cannot be regenerated: %s", why)
		}
		pageKey := strings.TrimSpace(str(arguments["page_key"]))
		version := strings.TrimSpace(str(arguments["wiki_version_id"]))
		wikiID, _, nested := strings.Cut(pageKey, "/")
		if !nested || wikiID == "" || version == "" {
			return nil, spi.Failf(spi.KindValue, "generate_page needs page_key and wiki_version_id")
		}
		repoConfig := object(arguments["repo_config"])
		if own := GeneratedWikiID(repoConfig, str(repoConfig["branch"])); own != "" && own != wikiID {
			return nil, spi.Failf(spi.KindValue, "page %s is not a page of this toolkit's wiki %s", pageKey, own)
		}
		manifestKey, manifest, listed, err := newestManifest(ctx, store, wikiID)
		if err != nil {
			return nil, err
		}
		if newest := str(manifest["wiki_version_id"]); newest != version {
			return nil, spi.Failf(spi.KindValue,
				"only a page of the newest wiki version (%s) can be regenerated; %s is an older version", newest, version)
		}
		entry, inManifest := manifestEntry(manifest, wikiID, pageKey)
		if !inManifest {
			return nil, spi.Failf(spi.KindNotFound, "page %s is not in version %s of the wiki", pageKey, version)
		}
		arguments["wiki_id"] = wikiID
		arguments["page_id"] = str(entry["page_id"])
		arguments["commit_hash"] = str(manifest["commit_hash"])
		// A plan the manifest names must be read: without it the engine
		// would refuse the page as "kept no plan", which is not the cause.
		if planKey := str(manifest["plan_key"]); planKey != "" {
			plan, err := store.Download(ctx, DefaultBucket, planKey)
			if err != nil {
				if isStop(err) {
					return nil, err
				}
				return nil, spi.Failf(spi.KindRuntime, "the version's plan %s could not be read: %v", planKey, err)
			}
			arguments["plan"] = string(plan)
		}
		// The overview is optional (a run may write none), but one that is
		// there must be read: a page drafted without it would be worse.
		if overviewKey := wikiID + "/" + repositoryContextName; listed[overviewKey] {
			overview, err := store.Download(ctx, DefaultBucket, overviewKey)
			if err != nil {
				if isStop(err) {
					return nil, err
				}
				return nil, spi.Failf(spi.KindRuntime, "the repository overview could not be read: %v", err)
			}
			arguments["repository_context"] = string(overview)
		}
		if err := tc.Checkpoint(); err != nil {
			return nil, err
		}
		result, err := engine(ctx, arguments, tc)
		if err != nil || result == nil || !Truthy(result["success"]) {
			return result, err
		}
		if err := landPage(ctx, store, lock, result, wikiID, manifestKey, pageKey); err != nil {
			return nil, err
		}
		return result, nil
	}
}

// landPage uploads the regenerated page under its own key, then records it
// in the manifest: read, update this page's entry, write back, all while
// holding the wiki's manifest key for the fleet, so two regenerations of
// pages of one wiki never overwrite each other's entry (the artifact store
// has no conditional write). Both objects are marked uploaded, so the
// runner's own upload leaves them alone. Only a stop is returned; any other
// failure is reported in band.
func landPage(ctx context.Context, store artifacts.Store, lock KeyLock, result map[string]any, wikiID, manifestKey, pageKey string) error {
	artifactsList, _ := result["artifacts"].([]any)
	for _, raw := range artifactsList {
		artifact := object(raw)
		name := str(artifact["name"])
		if artifact == nil || name != pageKey {
			continue
		}
		if err := uploadWithRetry(ctx, store, name, []byte(str(artifact["data"]))); err != nil {
			if isStop(err) {
				return err
			}
			// The engine has already indexed the new text: say so, and that
			// regenerating the page again brings the two back together.
			result["success"] = false
			result["error"] = "The page was regenerated and indexed for wiki search, but it could not be saved, so the reader still shows the previous text. Regenerate the page again. " + err.Error()
			return nil
		}
		artifact["_uploaded_directly"] = true
	}
	page := object(result["page"])
	if page == nil {
		return nil
	}
	project, _ := ProjectFromContext(ctx)
	unlock, err := lock(ctx, "deepwiki-manifest:"+project+"/"+wikiID)
	if err != nil {
		if isStop(err) {
			return err
		}
		appendError(result, "The page was regenerated but the wiki's manifest could not be locked to record it: "+err.Error())
		return nil
	}
	defer unlock()
	// Read under the lock: the manifest this run started from may be stale.
	body, err := store.Download(ctx, DefaultBucket, manifestKey)
	if err != nil {
		if isStop(err) {
			return err
		}
		appendError(result, "The page was regenerated but the wiki's manifest could not be read to record it: "+err.Error())
		return nil
	}
	var fresh map[string]any
	if json.Unmarshal(body, &fresh) != nil || !PatchManifestPage(fresh, pageKey, page) {
		return nil
	}
	encoded, _ := json.MarshalIndent(fresh, "", "  ")
	if err := store.Upload(ctx, DefaultBucket, manifestKey, encoded); err != nil {
		if isStop(err) {
			return err
		}
		appendError(result, "The page was regenerated but the wiki's manifest could not be updated to record it: "+err.Error())
	}
	return nil
}

// uploadAttempts is how often landPage tries to save the page: a page the
// index already holds and the bucket does not is worth a few tries.
const uploadAttempts = 3

func uploadWithRetry(ctx context.Context, store artifacts.Store, name string, data []byte) error {
	var err error
	for attempt := range uploadAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		if err = store.Upload(ctx, DefaultBucket, name, data); err == nil || isStop(err) {
			return err
		}
	}
	return err
}

// KeyLock holds a key for the fleet until the returned unlock is called
// (spi.Manager.LockKey).
type KeyLock func(ctx context.Context, key string) (unlock func(), err error)

func isStop(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, spi.ErrCancelled)
}

func appendError(result map[string]any, message string) {
	list, _ := result["errors"].([]any)
	result["errors"] = append(list, message)
}

// artifactStore is the invocation's bucket store, or why there is none.
func artifactStore(transport ArtifactClientFactory, arguments map[string]any) (artifacts.Store, string) {
	llmSettings := object(arguments["llm_settings"])
	if len(llmSettings) == 0 || transport == nil {
		return nil, "the request carries no artifact transport"
	}
	client, err := transport(llmSettings)
	if err != nil {
		return nil, err.Error()
	}
	store, ok := client.(artifacts.Store)
	if !ok || client == nil {
		return nil, "the artifact transport cannot read objects"
	}
	return store, ""
}

// newestManifest is the key and body of the wiki's newest manifest, and
// the keys the wiki holds.
func newestManifest(ctx context.Context, store artifacts.Store, wikiID string) (string, map[string]any, map[string]bool, error) {
	objects, err := store.List(ctx, DefaultBucket, wikiID+"/")
	if err != nil {
		if isStop(err) {
			return "", nil, nil, err
		}
		return "", nil, nil, spi.Failf(spi.KindRuntime, "the wiki's objects cannot be listed: %v", err)
	}
	var ids []string
	listed := map[string]bool{}
	for _, object := range objects {
		listed[object.Key] = true
	}
	versions := wikiVersions(wikiID, objects)
	for id, version := range versions {
		if len(version.manifests) > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return "", nil, nil, spi.Failf(spi.KindNotFound, "wiki %s has no manifest; generate it first", wikiID)
	}
	sort.Slice(ids, func(i, j int) bool { return newer(ids[i], ids[j]) })
	key := versions[ids[0]].manifests[0]
	body, err := store.Download(ctx, DefaultBucket, key)
	if err != nil {
		if isStop(err) {
			return "", nil, nil, err
		}
		return "", nil, nil, spi.Failf(spi.KindRuntime, "the wiki's manifest cannot be read: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(body, &manifest); err != nil {
		return "", nil, nil, spi.Failf(spi.KindRuntime, "the wiki's manifest is not JSON: %v", err)
	}
	if str(manifest["wiki_version_id"]) == "" {
		manifest["wiki_version_id"] = ids[0]
	}
	return key, manifest, listed, nil
}

// manifestEntry finds pageKey in the manifest's pages: a v3 object entry, or
// a bare key (schema 1 and 2, which name no planner id, and may list the key
// under the wiki id rather than with it).
func manifestEntry(manifest map[string]any, wikiID, pageKey string) (map[string]any, bool) {
	pages, _ := manifest["pages"].([]any)
	for _, page := range pages {
		if key, ok := page.(string); ok && (key == pageKey || wikiID+"/"+key == pageKey) {
			return map[string]any{"key": key}, true
		}
		if entry := object(page); entry != nil && str(entry["key"]) == pageKey {
			return entry, true
		}
	}
	return nil, false
}

// PatchManifestPage records a regenerated page in a manifest: its entry's
// status and suggested questions from the engine, its error removed, and the
// page taken out of failed_pages. It reports whether anything changed.
func PatchManifestPage(manifest map[string]any, pageKey string, page map[string]any) bool {
	changed := false
	pages, _ := manifest["pages"].([]any)
	for _, raw := range pages {
		entry := object(raw)
		if entry == nil || str(entry["key"]) != pageKey {
			continue
		}
		entry["status"] = firstTruthy(page["status"], "ok")
		delete(entry, "error")
		if questions, ok := page["suggested_questions"].([]any); ok {
			entry["suggested_questions"] = questions
		}
		changed = true
	}
	if failed, ok := manifest["failed_pages"].([]any); ok {
		kept := make([]any, 0, len(failed))
		for _, raw := range failed {
			if str(object(raw)["key"]) == pageKey {
				changed = true
				continue
			}
			kept = append(kept, raw)
		}
		manifest["failed_pages"] = kept
	}
	return changed
}
