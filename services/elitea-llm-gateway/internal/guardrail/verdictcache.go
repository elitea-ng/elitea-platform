package guardrail

// verdictcache.go — the per-run cache of detector results (ADR-0058
// decision 3, "One poisoned document is one fact"; story E1.17, issue 2565).
//
// The gateway reads the whole conversation on every model call, so a tool
// result or an envelope that sits in the history is read again on every
// later step of a run. The cache keeps, per run, the result of each
// detector on each untrusted part, so a part is scanned once per run and a
// slow detector (a classifier over HTTP) is not called again for the same
// text.
//
// # The key
//
//	(tenant, project, execution id)   the run: RunScope
//	keyed digest of the part's text   Env.ContentDigest: HMAC, never the text
//	row revision                      Row.Revision: SHA-256 of the stored row
//	                                  and of each built-in pack it uses
//	detector index                    the detector's place in the row
//	part kind                         tool_result or envelope: a detector
//	                                  may read the two differently
//	attestation state                 a desktop-signed request (E9.11b) and
//	                                  a trusted one never share an entry
//
// A seam view of the injection heuristic (units.go) is kept under the
// digests of the parts it reads, so a boundary is read once per run too.
//
// So the same text in two runs, two projects or two tenants never shares an
// entry, a changed row or a changed built-in pack misses, and the cache
// holds no plaintext and no plain hash. Without a content digest key, or on
// a request that names no run, nothing is cached: a miss only costs a scan.
//
// # What is cached
//
// Only parts of kind tool_result and envelope on a request a trusted
// assembler built (Part.Kind; parts.go). The caller's own turn is small and
// changes every call. The value is the detector's findings in the part
// (offsets, labels, scores, confidence), never text: a masked detector's
// result is its spans, applied to the current text of the part, which is
// valid because the key is a digest of exactly that text. A detector that
// failed is never cached (the next call retries), and neither is a part
// whose result depends on its neighbours (a finding that crosses into
// another part) or that was not read in full (partial_coverage).
//
// A hit still produces the verdict, the outcome and the signal of the model
// call: the pipeline replays the cached findings through the same path as
// a scan. Only the detector run is skipped. On a detector that reads parts
// together (regex, the generic http adapter, the vendor adapters' units), a
// cached part next to a part that is scanned is scanned again with it, so a
// match across the two is still found.
//
// When a detector fails on the parts it scans, a row with fail mode open
// still records the findings the cache holds for the request's other parts
// (with detector_error and partial_coverage): a block action refuses the
// request and a mask action masks them. The outcome of a served request
// stays error_open, so the fail-open counter and its alert still count the
// failure.
//
// # Bounds
//
// The cache has cacheShards shards, each with its own mutex. A shard holds
// at most maxCachedRuns/cacheShards runs and maxCacheBytes/cacheShards
// bytes; the least recently used run is evicted first. A run holds at most
// maxRunParts entries and maxRunBytes bytes; its oldest entry goes first. A
// run unused for runIdleTTL is dropped. Every eviction only costs a scan.

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// The bounds of the cache.
const (
	cacheShards   = 16
	maxCachedRuns = 4096
	maxCacheBytes = 32 << 20
	maxRunParts   = 256
	maxRunBytes   = 64 << 10
	runIdleTTL    = 30 * time.Minute
	// entryOverhead is the accounted size of an entry beside its key and
	// findings (map slot, list position, slice headers).
	entryOverhead = 96
	// findingSize is the accounted size of one finding beside its strings.
	findingSize = 48
)

// RunScope names the run whose results one cache entry may serve.
type RunScope struct {
	Tenant    string
	Project   string
	Execution string
}

// valid reports whether the scope names a run: an execution id and a
// project.
func (s RunScope) valid() bool { return s.Execution != "" && s.Project != "" }

type cacheKey struct {
	digest   string
	revision string
	detector int
	// kind is the part kind (or, for a seam, its view class).
	kind PartKind
	// attested is the attestation state of the request (Part.Attested,
	// ADR-0058 E9.11b): a result of a request a desktop signed never serves
	// one a trusted assembler built, nor the reverse.
	attested bool
}

type cacheEntry struct {
	findings []Finding
	size     int
}

type cacheRun struct {
	scope    RunScope
	elem     *list.Element
	entries  map[cacheKey]cacheEntry
	order    []cacheKey
	bytes    int
	lastUsed time.Time
}

type cacheShard struct {
	mu    sync.Mutex
	runs  map[RunScope]*cacheRun
	lru   list.List // front: most recently used
	bytes int
}

// VerdictCache is the per-run cache of detector results. It is safe for
// concurrent use; the zero value is not usable, use NewVerdictCache.
type VerdictCache struct {
	seed   maphash.Seed
	shards [cacheShards]cacheShard
	now    func() time.Time

	hits, misses, evictions atomic.Uint64
}

// NewVerdictCache returns an empty cache.
func NewVerdictCache() *VerdictCache {
	c := &VerdictCache{seed: maphash.MakeSeed(), now: time.Now}
	for i := range c.shards {
		c.shards[i].runs = map[RunScope]*cacheRun{}
	}
	return c
}

// CacheStats are the counts of one cache (the gateway counters sum every
// cache of the process).
type CacheStats struct {
	Hits, Misses, Evictions uint64
	Runs, Bytes             int
}

// Stats returns the counts and the size of the cache.
func (c *VerdictCache) Stats() CacheStats {
	s := CacheStats{Hits: c.hits.Load(), Misses: c.misses.Load(), Evictions: c.evictions.Load()}
	for i := range c.shards {
		sh := &c.shards[i]
		sh.mu.Lock()
		s.Runs += len(sh.runs)
		s.Bytes += sh.bytes
		sh.mu.Unlock()
	}
	return s
}

func (c *VerdictCache) shard(s RunScope) *cacheShard {
	var h maphash.Hash
	h.SetSeed(c.seed)
	_, _ = h.WriteString(s.Tenant)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(s.Project)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(s.Execution)
	return &c.shards[h.Sum64()%cacheShards]
}

// get returns a copy of the cached findings of key in run s.
func (c *VerdictCache) get(s RunScope, key cacheKey) ([]Finding, bool) {
	sh := c.shard(s)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	run := sh.runs[s]
	now := c.now()
	if run != nil && now.Sub(run.lastUsed) > runIdleTTL {
		c.dropRun(sh, run)
		run = nil
	}
	if run == nil {
		return nil, false
	}
	e, ok := run.entries[key]
	if !ok {
		return nil, false
	}
	run.lastUsed = now
	sh.lru.MoveToFront(run.elem)
	return append([]Finding(nil), e.findings...), true
}

// put stores the findings of key in run s, evicting what the bounds
// require.
func (c *VerdictCache) put(s RunScope, key cacheKey, findings []Finding) {
	e := cacheEntry{findings: append([]Finding(nil), findings...), size: entrySize(key, findings)}
	if e.size > maxRunBytes {
		return
	}
	sh := c.shard(s)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	now := c.now()
	run := sh.runs[s]
	if run != nil && now.Sub(run.lastUsed) > runIdleTTL {
		c.dropRun(sh, run)
		run = nil
	}
	if run == nil {
		run = &cacheRun{scope: s, entries: map[cacheKey]cacheEntry{}}
		run.elem = sh.lru.PushFront(run)
		sh.runs[s] = run
	}
	run.lastUsed = now
	sh.lru.MoveToFront(run.elem)
	if old, ok := run.entries[key]; ok {
		run.bytes -= old.size
		sh.bytes -= old.size
	} else {
		run.order = append(run.order, key)
	}
	run.entries[key] = e
	run.bytes += e.size
	sh.bytes += e.size
	for len(run.entries) > maxRunParts || run.bytes > maxRunBytes {
		c.dropOldestEntry(sh, run)
	}
	for len(sh.runs) > maxCachedRuns/cacheShards || sh.bytes > maxCacheBytes/cacheShards {
		oldest := sh.lru.Back().Value.(*cacheRun)
		c.dropRun(sh, oldest)
	}
	// Idle runs at the back go too, so a quiet replica gives memory back.
	for back := sh.lru.Back(); back != nil; back = sh.lru.Back() {
		r := back.Value.(*cacheRun)
		if now.Sub(r.lastUsed) <= runIdleTTL {
			break
		}
		c.dropRun(sh, r)
	}
}

func (c *VerdictCache) dropOldestEntry(sh *cacheShard, run *cacheRun) {
	for len(run.order) > 0 {
		k := run.order[0]
		run.order = run.order[1:]
		if e, ok := run.entries[k]; ok {
			delete(run.entries, k)
			run.bytes -= e.size
			sh.bytes -= e.size
			c.evicted(1)
			return
		}
	}
}

func (c *VerdictCache) dropRun(sh *cacheShard, run *cacheRun) {
	sh.lru.Remove(run.elem)
	delete(sh.runs, run.scope)
	sh.bytes -= run.bytes
	c.evicted(uint64(len(run.entries)))
}

func (c *VerdictCache) evicted(n uint64) {
	if n == 0 {
		return
	}
	c.evictions.Add(n)
	metrics.GuardrailVerdictCacheEvictions.Add(n)
}

func (c *VerdictCache) hit() {
	c.hits.Add(1)
	metrics.GuardrailVerdictCacheHits.Inc()
}

func (c *VerdictCache) miss() {
	c.misses.Add(1)
	metrics.GuardrailVerdictCacheMisses.Inc()
}

// entrySize is the accounted size of one entry.
func entrySize(key cacheKey, findings []Finding) int {
	n := entryOverhead + len(key.digest) + len(key.revision)
	for _, f := range findings {
		n += findingSize + len(f.Label) + len(f.Confidence)
	}
	return n
}

// ---------------------------------------------------------------------------
// detector revision

// packRevisions are the revisions of the built-in rule packs: a change to a
// pack's data or code changes the revision of every row that uses it.
var packRevisions = map[string]func() string{
	TypeSecrets: func() string {
		sum := sha256.Sum256(secretRulesJSON)
		return hex.EncodeToString(sum[:])
	},
	TypePersonalData: func() string { return personalDataPackRevision },
	TypeInjectionHeuristic: func() string {
		p, err := loadInjectionPack()
		if err != nil {
			return ""
		}
		return p.revision
	},
}

// personalDataPackRevision names the personal_data rules (code, not data):
// raise it when a rule or a verifier changes.
const personalDataPackRevision = "1"

// rowRevision is the revision of a compiled row: the SHA-256 of its name,
// its stored data (JSON with sorted keys) and the revision of each built-in
// pack its detectors use; "" (never cached) when the data does not marshal.
func rowRevision(name string, data map[string]any, detectors []*Detector) string {
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{0})
	raw, err := json.Marshal(data)
	if err != nil {
		// No revision: the row's results are never cached.
		return ""
	}
	h.Write(raw)
	for _, d := range detectors {
		h.Write([]byte{0})
		h.Write([]byte(d.Type))
		if rev, ok := packRevisions[d.Type]; ok {
			h.Write([]byte{0})
			h.Write([]byte(rev()))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
