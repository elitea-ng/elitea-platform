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
// A page that changed is embedded with the wiki's embedding model and the
// question's bearer; when the model plane refuses, it is indexed for keyword
// search only (the engine logs it), and the question goes on.
//
// THE STEADY STATE MAKES NO ENGINE CALL. After a sync completes, the host
// remembers a digest of what it saw (the newest version and every page's
// fingerprint) for that project and wiki. The next question lists the
// folder and reads the manifest, and when the digest is the same it stops
// there. After a generation every page is read once (nothing is recorded for
// the new version yet) and found unchanged. A wiki with no sections takes
// every page the first time (the backfill); the second time finds every
// fingerprint recorded and does nothing.
//
// SyncWikiSections is the one entry point: Invoke calls it before a
// question, and the wiki_query family before it hands a resolved wiki to
// ask or deep_research.
//
// A SYNC NEVER FAILS THE QUESTION. Whatever goes wrong (no artifact
// transport, an engine that predates the tool, a listing that fails, a
// publish holding the wiki) is logged and the question is answered from the
// index as it is. A cancellation is the one error returned.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// syncMemoTTL is how long a remembered digest stands in for a sync: a
	// bound on what an index changed behind this host's back can miss.
	syncMemoTTL = time.Hour
	// syncMemoEntries bounds the memo; it starts over when full.
	syncMemoEntries = 4096
)

// syncMemo remembers, per project and wiki as a question names it, the
// wiki id and the digest of the bucket the last complete sync saw.
type syncMemo struct {
	mu      sync.Mutex
	entries map[string]syncMemoEntry
}

type syncMemoEntry struct {
	wikiID string
	digest string
	at     time.Time
}

func (m *syncMemo) get(key string) (syncMemoEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[key]
	if !ok || time.Since(entry.at) > syncMemoTTL {
		return syncMemoEntry{}, false
	}
	return entry, true
}

func (m *syncMemo) put(key string, entry syncMemoEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil || len(m.entries) >= syncMemoEntries {
		m.entries = map[string]syncMemoEntry{}
	}
	entry.at = time.Now()
	m.entries[key] = entry
}

// bucketDigest is what a sync saw: the version and every page's fingerprint.
func bucketDigest(version string, pages []SyncPage) string {
	hash := sha256.New()
	hash.Write([]byte(version))
	for _, page := range pages {
		hash.Write([]byte{0})
		hash.Write([]byte(page.Key))
		hash.Write([]byte{0})
		hash.Write([]byte(page.Fingerprint))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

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

// SyncWikiSections syncs the section index of the wiki params name (a
// question's merged parameters: repo_config, repo_identifier_override and
// llm_settings) with its pages in the bucket. See the file comment. It
// returns an error only for a cancellation; everything else is logged.
func (r *Runner) SyncWikiSections(ctx context.Context, params Params, tc *spi.Context) error {
	if r.syncTool == nil {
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
		"error", err)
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
	project, err := ProjectFromContext(ctx)
	if err != nil {
		return err
	}
	named, _ := json.Marshal([]any{project, wiki["repo_config"], wiki["repo_identifier_override"]})
	memoKey := string(named)
	read := func(ctx context.Context, key string) ([]byte, error) {
		return store.Download(ctx, DefaultBucket, key)
	}
	// The steady state: the bucket is what the last complete sync saw.
	if seen, ok := r.syncMemo.get(memoKey); ok {
		listed, err := store.List(ctx, DefaultBucket, seen.wikiID+"/")
		if err != nil {
			return fmt.Errorf("listing the wiki's pages: %w", err)
		}
		version, pages, err := NewestVersionPages(ctx, seen.wikiID, listed, read)
		if err != nil {
			return err
		}
		if bucketDigest(version, pages) == seen.digest {
			return nil
		}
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
	version, pages, err := NewestVersionPages(ctx, wikiID, listed, read)
	if err != nil || version == "" || len(pages) == 0 {
		return err
	}
	done := syncMemoEntry{wikiID: wikiID, digest: bucketDigest(version, pages)}
	if indexed := str(probe["indexed_version"]); indexed != "" && indexed != version {
		// The index holds another version (a generation published one this
		// bucket does not show yet): nothing of this one is synced until
		// the bucket changes.
		r.syncMemo.put(memoKey, done)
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
		r.syncMemo.put(memoKey, done)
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
	r.syncMemo.put(memoKey, done)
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
