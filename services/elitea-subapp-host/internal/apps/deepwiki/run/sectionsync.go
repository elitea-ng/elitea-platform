package run

// Keeping the engine's wiki section index in step with the bucket (#4013).
//
// The engine indexes a wiki's page sections when a generation publishes
// (#3991), and the grounded ask searches them. Two things change the pages
// without a generation: a reader edits one (the web saves it straight into
// the artifact bucket), and a wiki generated before the section index has
// pages and no sections. The engine cannot see either: only this host reads
// the bucket, and only inside an invocation, with its callback grant.
//
// So before every question about a wiki (ask, deep_research, search_wiki,
// read_wiki_page) the host syncs, in three engine calls of the internal
// sync_wiki_sections tool:
//
//  1. a probe: the engine names the wiki as the question names it (never an
//     id this host picks) and says whether its index holds it. A wiki the
//     index does not hold ends the sync: nothing to index into.
//  2. the host lists the wiki's folder, reads the newest version's manifest,
//     and sends every page key with a fingerprint: the object's
//     modification time and size. The engine answers the pages whose
//     fingerprint is not the one it recorded.
//  3. the host reads those pages and sends their markdown. The engine splits
//     each again and, when its sections changed, replaces them and drops
//     their old vectors, in one transaction under the wiki's publish lock;
//     an unchanged page only has its fingerprint recorded.
//
// In steady state that is a probe, a listing, a manifest read and one
// comparison: no page is read. After a generation every page is read once
// (nothing is recorded for the new version yet) and found unchanged. A wiki
// with no sections takes every page the first time (the backfill); the
// second time finds every fingerprint recorded and does nothing.
//
// A SYNC NEVER FAILS THE QUESTION. Whatever goes wrong (no artifact
// transport, an engine that predates the tool, a listing that fails, a
// publish holding the wiki) is logged and the question is answered from the
// index as it is. A cancellation is the one error returned.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// SyncWikiSectionsTool is the engine's section index sync: internal, called
// by this host before a question, never a toolkit tool.
const SyncWikiSectionsTool = "sync_wiki_sections"

// sectionSyncTools are the questions a sync runs before.
var sectionSyncTools = map[string]bool{
	"ask": true, "deep_research": true, SearchWikiTool: true, ReadWikiPageTool: true,
}

const (
	// maxSyncPageBytes is the largest page a sync reads: a wiki page is
	// kilobytes, and one past this is left to the next generation.
	maxSyncPageBytes = 4 << 20
	// maxSyncBatchBytes bounds the markdown one engine call carries.
	maxSyncBatchBytes = 8 << 20
	// maxSyncPages is the most pages one sync sends; the engine's own bound.
	maxSyncPages = 2000
)

// SyncPage is one page of the newest version as the sync sends it.
type SyncPage struct {
	Key         string
	Fingerprint string
	Size        int64
}

// pageFingerprint is what changes when a page is rewritten: the object's
// modification time and its size.
func pageFingerprint(object artifacts.Object) string {
	return strings.TrimSpace(object.ModifiedAt) + "|" + strconv.FormatInt(object.SizeBytes, 10)
}

// NewestVersionPages is the newest version of wikiID in a listing of its
// folder, and that version's markdown pages with their fingerprints, in key
// order. The pages are the ones its manifest names (read with read), as full
// object keys; a page the listing does not hold is left out. "" and no pages
// when the folder holds no manifest.
func NewestVersionPages(ctx context.Context, wikiID string, listed []artifacts.Object,
	read func(ctx context.Context, key string) ([]byte, error),
) (string, []SyncPage, error) {
	newest := ""
	for id, version := range wikiVersions(wikiID, listed) {
		if len(version.manifests) > 0 && (newest == "" || newer(id, newest)) {
			newest = id
		}
	}
	if newest == "" {
		return "", nil, nil
	}
	raw, err := read(ctx, ManifestKey(wikiID, newest))
	if err != nil {
		return "", nil, fmt.Errorf("reading the manifest of version %s: %w", newest, err)
	}
	var manifest struct {
		Pages []json.RawMessage `json:"pages"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return "", nil, fmt.Errorf("the manifest of version %s is not readable: %w", newest, err)
	}
	objects := make(map[string]artifacts.Object, len(listed))
	for _, object := range listed {
		objects[object.Key] = object
	}
	seen := map[string]bool{}
	var pages []SyncPage
	for _, entry := range manifest.Pages {
		relative := NormalisePageID(wikiID, ManifestPageKey(entry))
		if !pageID.MatchString(relative) {
			continue
		}
		key := wikiID + "/" + relative
		object, listedPage := objects[key]
		if !listedPage || seen[key] {
			continue
		}
		seen[key] = true
		pages = append(pages, SyncPage{Key: key, Fingerprint: pageFingerprint(object), Size: object.SizeBytes})
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Key < pages[j].Key })
	return newest, pages, nil
}

// syncSections runs the sync before a question (see the file comment). It
// returns an error only for a cancellation.
func (r *Runner) syncSections(ctx context.Context, tool string, params Params, tc *spi.Context) error {
	if r.syncTool == nil || !sectionSyncTools[tool] {
		return nil
	}
	err := r.syncSectionsOnce(ctx, params, tc)
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, spi.ErrCancelled) {
		return err
	}
	r.logger().Warn("the wiki's section index was not synced with its pages; the question reads the index as it is",
		"tool", tool, "error", err)
	return nil
}

func (r *Runner) syncSectionsOnce(ctx context.Context, params Params, tc *spi.Context) error {
	// Only an engine that LISTS the tool is asked: an older one, or one that
	// does not list its tools, is left alone rather than tried.
	if r.syncServed != nil {
		if served, known := r.syncServed(ctx); !known || !served {
			return nil
		}
	}
	llmSettings := object(params["llm_settings"])
	if len(llmSettings) == 0 || r.Artifacts == nil {
		return nil
	}
	client, err := r.Artifacts(llmSettings)
	if err != nil || client == nil {
		return err
	}
	store, ok := client.(artifacts.Store)
	if !ok {
		return nil
	}
	wiki := map[string]any{
		"repo_config":              ExtractRepoConfig(params).Map(),
		"repo_identifier_override": params["repo_identifier_override"],
		"llm_settings":             llmSettings,
	}
	probe, err := r.callSync(ctx, wiki, nil, tc)
	if err != nil {
		return err
	}
	wikiID := str(probe["wiki_id"])
	if str(probe["state"]) != "indexed" || !wikiFolderID.MatchString(wikiID) {
		return nil
	}
	listed, err := store.List(ctx, DefaultBucket, wikiID+"/")
	if err != nil {
		return fmt.Errorf("listing the wiki's pages: %w", err)
	}
	version, pages, err := NewestVersionPages(ctx, wikiID, listed, func(ctx context.Context, key string) ([]byte, error) {
		return store.Download(ctx, DefaultBucket, key)
	})
	if err != nil || version == "" || len(pages) == 0 {
		return err
	}
	if indexed := str(probe["indexed_version"]); indexed != "" && indexed != version {
		// The index holds another version (a generation published one this
		// bucket does not show yet): nothing of this one is synced.
		return nil
	}
	if len(pages) > maxSyncPages {
		pages = pages[:maxSyncPages]
	}
	wiki["wiki_version_id"] = version
	entries := make([]any, 0, len(pages))
	byKey := make(map[string]SyncPage, len(pages))
	for _, page := range pages {
		entries = append(entries, map[string]any{"page_key": page.Key, "fingerprint": page.Fingerprint})
		byKey[page.Key] = page
	}
	compared, err := r.callSync(ctx, wiki, entries, tc)
	if err != nil {
		return err
	}
	stale := stringList(compared["stale"])
	if len(stale) == 0 {
		return nil
	}
	reindexed := 0
	var batch []any
	batchBytes := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		result, err := r.callSync(ctx, wiki, batch, tc)
		batch, batchBytes = nil, 0
		if err != nil {
			return err
		}
		reindexed += len(stringList(result["reindexed"]))
		return nil
	}
	for _, key := range stale {
		page, ok := byKey[key]
		if !ok || page.Size > maxSyncPageBytes {
			continue
		}
		if err := tc.Checkpoint(); err != nil {
			return err
		}
		body, err := store.Download(ctx, DefaultBucket, key)
		if err != nil {
			return fmt.Errorf("reading the page %s: %w", key, err)
		}
		if batchBytes+len(body) > maxSyncBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, map[string]any{"page_key": key, "fingerprint": page.Fingerprint, "markdown": string(body)})
		batchBytes += len(body)
	}
	if err := flush(); err != nil {
		return err
	}
	if reindexed == 0 {
		return nil
	}
	return tc.Thinking(ctx, fmt.Sprintf("Re-indexed the sections of %d edited wiki page(s)", reindexed))
}

// callSync calls the engine's sync tool: a probe without pages, a sync with
// them. A result without success is an error.
func (r *Runner) callSync(ctx context.Context, wiki map[string]any, pages []any, tc *spi.Context) (map[string]any, error) {
	arguments := make(map[string]any, len(wiki)+1)
	for k, v := range wiki {
		arguments[k] = v
	}
	if pages != nil {
		arguments["pages"] = pages
	}
	result, err := r.syncTool(ctx, arguments, tc)
	if err != nil {
		return nil, err
	}
	if !Truthy(result["success"]) {
		return nil, EngineError(result)
	}
	return result, nil
}

// stringList reads a JSON list of strings.
func stringList(value any) []string {
	list, _ := value.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}
