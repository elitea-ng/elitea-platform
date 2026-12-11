package guardrail

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// Pipeline is the guardrail rows that apply to one request at one stage, with
// the run-time environment and the request's verdict collector.
type Pipeline struct {
	Stage     string
	Rows      []*Row
	Env       Env
	Collector *Collector
	// Cache is the per-run verdict cache (verdictcache.go) and Run the run
	// of the request; nil, or a Run without an execution id or a project,
	// caches nothing.
	Cache *VerdictCache
	Run   RunScope

	// digestMu guards digests, the keyed content digest of each part text
	// this pipeline has seen: a part is digested once per pipeline, not
	// once per detector.
	digestMu sync.Mutex
	digests  map[string]string
}

// Active reports whether the pipeline has a row to run.
func (p *Pipeline) Active() bool { return p != nil && len(p.Rows) > 0 }

// Holds reports whether a block or mask detector applies, so streamed output
// must be held back until it is checked. A flag-only pipeline holds nothing.
func (p *Pipeline) Holds() bool {
	if !p.Active() {
		return false
	}
	for _, row := range p.Rows {
		for _, d := range row.Detectors {
			if liveDetector(d) {
				return true
			}
		}
	}
	return false
}

// span is one byte range to mask, with the label of the first detector that
// asked for it.
type span struct {
	start, end int
	label      string
	// hold marks the span of a pending match (Finding.Pending): the stream
	// holds it back and masks it only when it releases it unresolved. Check
	// never sees one.
	hold bool
}

// segmentLocal marks a detector whose matches must not cross the boundary of
// a part, so it reads each part alone (units.go). The secrets detector is
// one: its private-key rule matches through the end of the text when a PEM
// block has no END line, and that end is the end of the part, not the end of
// the whole request.
type segmentLocal interface {
	segmentLocal()
}

// bound is a byte range.
type bound struct{ start, end int }

// result is the outcome of one pipeline run on one content.
type result struct {
	blocked *Verdict
	spans   []span
}

// detectorFilter selects the detectors one run evaluates.
type detectorFilter func(*Detector) bool

func allDetectors(*Detector) bool { return true }

// Check runs every detector of the pipeline on content. It returns the
// content with every mask span replaced, or blocked with the verdict of the
// detector that blocked (or failed closed).
func (p *Pipeline) Check(ctx context.Context, content string) (masked string, blocked *Verdict) {
	if !p.Active() {
		return content, nil
	}
	res := p.run(ctx, content, allDetectors, false)
	if res.blocked != nil {
		return "", res.blocked
	}
	return applyMasks(content, res.spans), nil
}

// run evaluates the selected detectors on one content. windowed marks a
// window of a streamed answer: its verdicts carry no locator (signal.go).
func (p *Pipeline) run(ctx context.Context, content string, filter detectorFilter, windowed bool) result {
	blocked, spans := p.runRows(ctx, []string{content}, nil, filter, windowed)
	if blocked != nil {
		return result{blocked: blocked}
	}
	return result{spans: spans[0]}
}

// runRows evaluates the selected detectors of every row on parts, in row
// order and in detector order. kinds holds the kind of each part (parts.go);
// nil (an output or a single content) is all user_turn parts with no claim.
// Each row runs under ONE deadline, its timeout. A block, or a failure of a
// closed row, stops the run: a later row sends no content anywhere. It
// returns the refusing verdict, or the mask spans of each part.
//
// The run is one guardrail check: its time, from the first row to the
// refusal or the last row, is gateway_guardrail_duration_seconds{stage}
// (ADR-0058 E8.22), recorded only when a detector ran.
func (p *Pipeline) runRows(ctx context.Context, parts []string, kinds []Part, filter detectorFilter, windowed bool) (*Verdict, [][]span) {
	started, ran := time.Now(), false
	defer func() {
		if ran {
			metrics.ObserveGuardrail(p.Stage, time.Since(started))
		}
	}()
	spans := make([][]span, len(parts))
	for _, row := range p.Rows {
		rowCtx, cancel := context.WithTimeout(ctx, row.Timeout)
		blocked := p.runRow(rowCtx, row, parts, kinds, filter, spans, windowed, &ran)
		cancel()
		if blocked != nil {
			return blocked, nil
		}
	}
	return nil, spans
}

// detectorParts returns the indexes of the parts that d reads: every part
// for content all, the parts in the untrusted scope for content untrusted
// and tool_results (Part.InUntrustedScope).
func detectorParts(d *Detector, n int, kinds []Part) []int {
	idx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if !narrowScope(d) || partAt(kinds, i).InUntrustedScope() {
			idx = append(idx, i)
		}
	}
	return idx
}

// claimedLabels is the claimed_part labels of the parts that hold a
// finding, in a fixed order; none on a trusted request (no claim is set).
// Only a claim of untrusted content (a tool result, an envelope) is a label:
// a plain user_turn claim says nothing a verdict did not already say, and
// leaving it out keeps the labels of every existing verdict as they were.
func claimedLabels(kinds []Part, found []partSpan) []string {
	var seen [2]bool
	order := [2]PartKind{PartToolResult, PartEnvelope}
	for _, s := range found {
		claimed := partAt(kinds, s.part).Claimed
		for i, kind := range order {
			if claimed == kind {
				seen[i] = true
			}
		}
	}
	var out []string
	for i, kind := range order {
		if seen[i] {
			out = append(out, ClaimedPartLabel(kind))
		}
	}
	return out
}

// runRow evaluates one row; ran is set when a detector runs.
func (p *Pipeline) runRow(ctx context.Context, row *Row, parts []string, kinds []Part, filter detectorFilter, spans [][]span, windowed bool, ran *bool) *Verdict {
	for di, d := range row.Detectors {
		if !filter(d) {
			continue
		}
		idx := detectorParts(d, len(parts), kinds)
		if len(idx) == 0 {
			// No part is in the scope of the detector (an untrusted or
			// tool_results detector on a request without such a part): no
			// run, no verdict.
			continue
		}
		*ran = true
		started := time.Now()
		views, perView, partial, err := p.scanDetector(ctx, row, di, d, parts, kinds, idx)
		latency := time.Since(started)
		v := Verdict{
			Stage: p.Stage, Row: row.Name, Detector: d.Name, DetectorType: d.Type,
			Action: d.Action, FailMode: row.FailMode, Slot: d.Slot, Windowed: windowed,
		}
		if err != nil {
			v.Labels = []string{LabelDetectorError}
			switch {
			case row.FailMode == FailClosed:
				v.Outcome = OutcomeErrorClosed
				p.Collector.add(v, latency)
				return &v
			case !anyFinding(d, views, perView):
				v.Outcome = OutcomeErrorOpen
				p.Collector.add(v, latency)
				continue
			}
			// Fail open, but the cache already knows a finding in a part of
			// this request: the finding is recorded on the verdict (with the
			// error and partial coverage), a block action still refuses the
			// request and a mask action still masks it. Any other action
			// keeps the outcome error_open (below), so the fail-open counter,
			// its alert and the guardrail_unavailable signal still see the
			// failure.
			partial = true
		}
		var found, attack, held []partSpan
		for i := range views {
			for _, f := range slotFindings(d, views[i].crossing(perView[i])) {
				if f.Pending {
					for _, ps := range views[i].spans(f) {
						ps.hold = true
						held = append(held, ps)
					}
					continue
				}
				v.Findings++
				// A finding label of a system form (slot:, confidence:,
				// claimed_part:, origin:, found_in:, ...) is dropped: only the
				// pipeline writes those, from the part list.
				if !guardrailoutcome.IsSystemLabel(f.Label) {
					v.Labels = append(v.Labels, f.Label)
				}
				if f.Score > v.MaxScore {
					v.MaxScore = f.Score
				}
				v.Confidence = guardrailoutcome.MaxConfidence(v.Confidence, findingConfidence(d.Type, f))
				spans := views[i].spans(f)
				found = append(found, spans...)
				if attackFinding(d, f) {
					if len(spans) == 0 {
						// A finding the gateway cannot place (an empty range)
						// is typed by the parts the detector read, never by
						// default as the caller's own turn.
						spans = views[i].spans(Finding{Whole: true})
					}
					attack = append(attack, spans...)
				}
			}
		}
		if partial {
			v.Labels = append(v.Labels, LabelPartialCoverage)
		}
		v.Labels = append(v.Labels, claimedLabels(kinds, found)...)
		if v.Findings > 0 && (d.Slot == SlotPromptInjection || len(attack) > 0) {
			labels, prov := attackTyping(kinds, attack, p.Env.ContentDigest)
			v.Labels = append(v.Labels, labels...)
			v.Provenance = prov
		}
		if !windowed {
			v.Locator = firstLocator(found, kinds)
		}
		switch {
		case v.Findings == 0:
			v.Outcome = OutcomePass
		case d.Action == ActionBlock:
			v.Outcome = OutcomeBlocked
			p.Collector.add(v, latency)
			return &v
		case d.Action == ActionMask:
			v.Outcome = OutcomeMasked
			for _, s := range found {
				spans[s.part] = append(spans[s.part], s.span)
			}
		case d.Action == ActionWarn:
			v.Outcome = OutcomeWarned
		default:
			v.Outcome = OutcomeFlagged
		}
		if err != nil {
			// The detector failed on a fail-open entry and the request is
			// served (a block returned above): error_open, as for any
			// failure, with the cached findings and their masks applied.
			v.Outcome = OutcomeErrorOpen
		}
		for _, s := range held {
			spans[s.part] = append(spans[s.part], s.span)
		}
		p.Collector.add(v, latency)
	}
	return nil
}

// MaskMarker returns the text that replaces a masked span.
func MaskMarker(label string) string { return "[REDACTED:" + label + "]" }

// mergeSpans sorts spans and joins overlapping or touching ones. The merged
// span keeps the label of its first member.
func mergeSpans(spans []span) []span {
	if len(spans) == 0 {
		return nil
	}
	sorted := append([]span(nil), spans...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		return sorted[i].end > sorted[j].end
	})
	out := []span{sorted[0]}
	for _, s := range sorted[1:] {
		last := &out[len(out)-1]
		if s.start <= last.end {
			if s.end > last.end {
				last.end = s.end
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// applyMasks replaces every span of content with its marker.
func applyMasks(content string, spans []span) string {
	return applyMasksFrom(content, spans, false)
}

// applyMasksFrom is applyMasks. With continued set, a span that starts at
// byte 0 continues a mask that an earlier release already marked: it removes
// its text and writes no second marker.
func applyMasksFrom(content string, spans []span, continued bool) string {
	merged := mergeSpans(spans)
	if len(merged) == 0 {
		return content
	}
	var b strings.Builder
	b.Grow(len(content))
	pos := 0
	for _, s := range merged {
		start, end := clamp(s.start, 0, len(content)), clamp(s.end, 0, len(content))
		if start < pos {
			start = pos
		}
		if end <= start {
			continue
		}
		b.WriteString(content[pos:start])
		if !continued || start != 0 {
			b.WriteString(MaskMarker(s.label))
		}
		pos = end
	}
	b.WriteString(content[pos:])
	return b.String()
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// segmentSeparator joins the parts that one detector call reads (units.go).
const segmentSeparator = "\n\n"

// CheckAll runs the pipeline on parts and returns each part masked, or
// blocked. A detector reads the parts as units.go describes. A mask span
// that covers a separator masks both parts it touches.
func (p *Pipeline) CheckAll(ctx context.Context, parts []string) ([]string, *Verdict) {
	return p.checkParts(ctx, parts, nil)
}

// checkParts runs every detector on parts; kinds holds their kinds.
func (p *Pipeline) checkParts(ctx context.Context, parts []string, kinds []Part) ([]string, *Verdict) {
	if !p.Active() || len(parts) == 0 {
		return parts, nil
	}
	blocked, spans := p.runRows(ctx, parts, kinds, allDetectors, false)
	if blocked != nil {
		return nil, blocked
	}
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = applyMasks(part, spans[i])
	}
	return out, nil
}

// anyFinding reports whether a view of d holds a finding that counts.
func anyFinding(d *Detector, views []view, perView [][]Finding) bool {
	for i := range views {
		if len(slotFindings(d, views[i].crossing(perView[i]))) > 0 {
			return true
		}
	}
	return false
}

// scanDetector runs d on the parts idx and returns the views it read with
// the findings of each. With the per-run verdict cache on, an untrusted
// part whose result the cache holds is not scanned: it comes back as a view
// of the whole part with the cached findings, so the caller treats a hit
// exactly as a scan; a seam view whose parts' result the cache holds is not
// scanned either. The results of the parts and seams that were scanned are
// stored (verdictcache.go says which). On an error nothing is stored, and
// the views and findings returned are the cache hits only.
func (p *Pipeline) scanDetector(ctx context.Context, row *Row, di int, d *Detector, parts []string, kinds []Part, idx []int) ([]view, [][]Finding, bool, error) {
	ctx = withSecretTarget(ctx, row.ID, d.Name)
	keys := p.cacheKeys(row, di, parts, kinds, idx)
	if keys == nil {
		views, partial := detectorViews(d, parts, kinds, idx, idx)
		perView, err := p.detectViews(ctx, d, views)
		return views, perView, partial, err
	}
	hits := map[int][]Finding{}
	for _, i := range idx {
		if k, ok := keys[i]; ok {
			if f, ok := p.Cache.get(p.Run, k); ok {
				hits[i] = f
			}
		}
	}
	_, local := d.impl.(segmentLocal)
	_, seams := d.impl.(seamReader)
	if !local && !seams {
		demoteJoinedNeighbours(hits, kinds, idx)
	}
	scan := make([]int, 0, len(idx))
	for _, i := range idx {
		if _, hit := hits[i]; hit {
			p.Cache.hit()
			continue
		}
		if _, ok := keys[i]; ok {
			p.Cache.miss()
		}
		scan = append(scan, i)
	}
	views, partial := detectorViews(d, parts, kinds, scan, idx)
	// A seam view whose parts all have keys is cached by their digests.
	seamKeys := map[int]cacheKey{}
	cached := map[int][]Finding{}
	run := make([]view, 0, len(views))
	runAt := make([]int, 0, len(views))
	for vi := range views {
		if views[vi].seam {
			if k, ok := seamKey(keys, views[vi]); ok {
				if f, ok := p.Cache.get(p.Run, k); ok {
					p.Cache.hit()
					cached[vi] = f
					continue
				}
				p.Cache.miss()
				seamKeys[vi] = k
			}
		}
		run = append(run, views[vi])
		runAt = append(runAt, vi)
	}
	ran, err := p.detectViews(ctx, d, run)
	if err != nil {
		var hv []view
		var hf [][]Finding
		for vi, f := range cached {
			hv, hf = append(hv, views[vi]), append(hf, f)
		}
		hv, hf = appendHits(hv, hf, hits, parts, kinds, idx)
		return hv, hf, partial, err
	}
	perView := make([][]Finding, len(views))
	for j, vi := range runAt {
		perView[vi] = ran[j]
	}
	for vi, f := range cached {
		perView[vi] = f
	}
	p.storeResults(keys, parts, views, perView, partLimit(d))
	for vi, k := range seamKeys {
		p.Cache.put(p.Run, k, perView[vi])
	}
	views, perView = appendHits(views, perView, hits, parts, kinds, idx)
	return views, perView, partial, nil
}

// appendHits adds a view of the whole part, with its cached findings, for
// every cache hit.
func appendHits(views []view, perView [][]Finding, hits map[int][]Finding, parts []string, kinds []Part, idx []int) ([]view, [][]Finding) {
	for _, i := range idx {
		if f, hit := hits[i]; hit {
			views = append(views, view{text: parts[i], segs: []seg{{part: i, viewEnd: len(parts[i])}}, class: partAt(kinds, i).viewClass()})
			perView = append(perView, f)
		}
	}
	return views, perView
}

// seamKey is the cache key of a seam view: the digests of the parts it
// reads, in order. A seam's text is fixed by those parts' texts (the window
// is a constant of the detector), so its findings, in view offsets, are
// too. ok is false when a part of the seam has no key.
func seamKey(keys map[int]cacheKey, v view) (cacheKey, bool) {
	var b strings.Builder
	var first cacheKey
	for n, sg := range v.segs {
		k, ok := keys[sg.part]
		if !ok {
			return cacheKey{}, false
		}
		if n == 0 {
			first = k
		}
		b.WriteString(k.digest)
		b.WriteByte(0)
	}
	if len(v.segs) == 0 {
		return cacheKey{}, false
	}
	return cacheKey{digest: "seam\x00" + b.String(), revision: first.revision, detector: first.detector, kind: v.class, attested: first.attested}, true
}

// demoteJoinedNeighbours drops from hits every cached part next to a part
// that will be scanned, for a detector that reads parts together (regex,
// the generic http adapter, the vendor adapters' units): the part is scanned
// again with its neighbour, so a match across the two is still found.
// Neighbours are consecutive parts of one view class in idx order, the
// order in which joinedViews and unitViews put parts side by side.
func demoteJoinedNeighbours(hits map[int][]Finding, kinds []Part, idx []int) {
	groups := map[PartKind][]int{}
	for _, i := range idx {
		c := partAt(kinds, i).viewClass()
		groups[c] = append(groups[c], i)
	}
	var demote []int
	for _, g := range groups {
		for n, i := range g {
			if _, hit := hits[i]; hit {
				continue
			}
			if n > 0 {
				demote = append(demote, g[n-1])
			}
			if n+1 < len(g) {
				demote = append(demote, g[n+1])
			}
		}
	}
	for _, i := range demote {
		delete(hits, i)
	}
}

// cacheKeys returns the cache key of every part of idx whose result may be
// cached, or nil when the cache is off for this run: no cache, no run, no
// row revision, no content digest key, or no untrusted part.
func (p *Pipeline) cacheKeys(row *Row, di int, parts []string, kinds []Part, idx []int) map[int]cacheKey {
	if p.Cache == nil || !p.Run.valid() || row.Revision == "" || p.Env.ContentDigest == nil {
		return nil
	}
	var keys map[int]cacheKey
	for _, i := range idx {
		k := partAt(kinds, i).Kind
		if k != PartToolResult && k != PartEnvelope {
			continue
		}
		digest := p.contentDigest(parts[i])
		if digest == "" {
			// The content digest key is missing: no key for any part.
			return nil
		}
		if keys == nil {
			keys = map[int]cacheKey{}
		}
		// The kind is in the key: a detector may read a tool result and an
		// envelope of the same text differently (toolResultReader).
		keys[i] = cacheKey{digest: digest, revision: row.Revision, detector: di, kind: k, attested: partAt(kinds, i).Attested}
	}
	return keys
}

// contentDigest is Env.ContentDigest of text, computed once per pipeline.
func (p *Pipeline) contentDigest(text string) string {
	p.digestMu.Lock()
	defer p.digestMu.Unlock()
	if d, ok := p.digests[text]; ok {
		return d
	}
	d := p.Env.ContentDigest(text)
	if p.digests == nil {
		p.digests = map[string]string{}
	}
	p.digests[text] = d
	return d
}

// storeResults caches the findings of every scanned part with a key that
// was read in full (and is not longer than limit, when limit is set) and
// whose findings all lie inside it.
func (p *Pipeline) storeResults(keys map[int]cacheKey, parts []string, views []view, perView [][]Finding, limit int) {
	covered := map[int]int{}
	byPart := map[int][]Finding{}
	tainted := map[int]bool{}
	for v := range views {
		if views[v].seam {
			continue
		}
		for _, sg := range views[v].segs {
			covered[sg.part] += sg.viewEnd - sg.viewStart
		}
		for _, f := range perView[v] {
			spans := views[v].spans(f)
			if len(spans) != 1 {
				// Crosses into another part, or cannot be placed: the result
				// depends on more than this part's text.
				for _, sg := range views[v].segs {
					tainted[sg.part] = true
				}
				continue
			}
			s := spans[0]
			whole := s.start == 0 && s.end == len(parts[s.part])
			byPart[s.part] = append(byPart[s.part], Finding{
				Start: s.start, End: s.end, Whole: f.Whole && whole,
				Label: f.Label, Score: f.Score, Confidence: f.Confidence,
			})
		}
	}
	for i, k := range keys {
		n, scanned := covered[i]
		if !scanned || n != len(parts[i]) || tainted[i] || (limit > 0 && len(parts[i]) > limit) {
			continue
		}
		p.Cache.put(p.Run, k, byPart[i])
	}
}
