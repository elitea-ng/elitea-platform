package guardrail

// units.go — the unit of analysis: what one detector call reads.
//
// A stage inspects a list of parts: the text of each message, each tool
// result and each tool-call argument value. A detector call reads a "view",
// and the pipeline maps every finding of a view back to the parts it covers.
// There are three kinds of detector:
//
//   - A detector without a limit (regex, the generic http adapter) reads all
//     its parts in one view, joined by segmentSeparator. So an http adapter
//     costs one round trip per stage.
//   - A segmentLocal detector (secrets) reads each part in its own view: a
//     match never crosses a message boundary.
//   - A boundedReader (the vendor adapters) has a vendor limit on the text of
//     one call. Its views are "units". A unit holds whole consecutive parts,
//     joined by segmentSeparator, up to the limit. A part that is longer than
//     the limit is split into units of at most the limit, at a white space
//     where one is near.
//
//   - A seamReader (the injection heuristic) reads each part in its own
//     view, and the boundary of two adjacent parts of one view class in a
//     "seam" view: up to seamWindow bytes before the boundary and up to
//     seamWindow bytes after it, taken from as many adjacent parts of that
//     class as it takes to fill them (so a phrase split over three short
//     parts is read whole). A seam keeps only the findings that cross parts
//     and start in the part just before its boundary (the rest the part
//     views or another seam already found), so a split phrase is found once
//     and each part's own result depends on that part alone (the per-run
//     verdict cache, verdictcache.go, which also keeps a seam's result by
//     the digests of the parts it read).
//   - A scanLimiter (the injection heuristic) reads at most scanLimit bytes
//     of a part; a longer part gives the verdict LabelPartialCoverage and is
//     never cached.
//
// A view never holds parts of two kinds (parts.go): the joined view is one
// view per kind, and a unit holds parts of one view class only (on a
// request that is not trusted every part is a user_turn, and the tool-role
// parts are still kept in their own units, as they always were).
//
// # The call bound
//
// A detector makes at most maxDetectorCalls unit calls on one run. When the
// parts need more units, the detector reads the NEWEST units only (the end
// of the conversation) and the verdict gets the label LabelPartialCoverage.
// The skipped text was the newest text of an earlier request in a normal
// conversation, so an earlier run read it. A long conversation is thus never
// a detector error.
//
// # Concurrency
//
// The unit calls of one detector run in parallel, at most
// detectorConcurrency at a time. They share the row deadline. The first error
// cancels the other calls of that detector.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// maxDetectorCalls bounds the unit calls of one detector on one run.
const maxDetectorCalls = 16

// detectorConcurrency bounds the unit calls of one detector in flight.
const detectorConcurrency = 4

// splitLookback is how far back (in bytes) a split looks for a white space.
const splitLookback = 256

// LabelPartialCoverage is the verdict label of a detector that did not read
// all the content: only the newest maxDetectorCalls units, a part longer
// than a scanLimiter's scanLimit, or (with LabelDetectorError) only the
// cached results of a call whose new parts failed.
const LabelPartialCoverage = "partial_coverage"

// boundedReader is a detector with a vendor limit on the text of one call.
// textLimit is in UTF-16 code units (textCost), the strictest count that a
// vendor uses for "characters".
type boundedReader interface {
	textLimit() int
}

// seamReader is a detector that reads each part alone and the boundaries of
// adjacent parts in seam views of seamWindow bytes per side.
type seamReader interface {
	seamWindow() int
}

// scanLimiter is a detector that reads at most scanLimit bytes of a part.
type scanLimiter interface {
	scanLimit() int
}

// partLimit is the longest part d reads in full; 0 when d reads any part
// in full.
func partLimit(d *Detector) int {
	if sl, ok := d.impl.(scanLimiter); ok {
		return sl.scanLimit()
	}
	return 0
}

// toolResultReader is a detector that reads a unit of tool results in a
// different way from other content (Azure Prompt Shields reads it as a
// document). The pipeline calls detectToolResults for a view of tool results
// and for a view of envelopes of a trusted request.
type toolResultReader interface {
	detectToolResults(ctx context.Context, env Env, stage, content string) ([]Finding, error)
}

// seg is one piece of one part inside a view. partStart is the byte offset
// of the piece in its part; viewStart and viewEnd are its bytes in the view.
type seg struct {
	part, partStart, viewStart, viewEnd int
}

// view is the text of one detector call.
type view struct {
	text string
	segs []seg
	// class is the view class of every part of the view (Part.viewClass).
	class PartKind
	// seam marks a seam view of a seamReader: only a finding that crosses
	// parts and starts in the part seamLeft (the part just before the
	// view's boundary) counts.
	seam     bool
	seamLeft int
}

// document reports whether a toolResultReader reads the view as a document:
// tool results, and the envelopes of a trusted request.
func (v *view) document() bool { return v.class == PartToolResult || v.class == PartEnvelope }

// partSpan is a byte range in one part.
type partSpan struct {
	part int
	span
}

// spans maps a finding of the view to byte ranges in the parts it covers. A
// Whole finding covers every piece of the view.
func (v *view) spans(f Finding) []partSpan {
	s, e := f.Start, f.End
	if f.Whole {
		s, e = 0, len(v.text)
	}
	var out []partSpan
	for _, sg := range v.segs {
		if e <= sg.viewStart || s >= sg.viewEnd {
			continue
		}
		n := sg.viewEnd - sg.viewStart
		start := sg.partStart + clamp(s-sg.viewStart, 0, n)
		end := sg.partStart + clamp(e-sg.viewStart, 0, n)
		if end > start {
			out = append(out, partSpan{part: sg.part, span: span{start: start, end: end, label: f.Label}})
		}
	}
	return out
}

// partAt is the kind of part i; a user_turn part with no claim when kinds
// does not name it.
func partAt(kinds []Part, i int) Part {
	if i < len(kinds) {
		return kinds[i]
	}
	return Part{Kind: PartUserTurn}
}

// joinedViews returns the parts idx joined by segmentSeparator: one view
// per kind, in the order the kinds first appear. A request that is not
// trusted has one kind, so one view, as before.
func joinedViews(parts []string, kinds []Part, idx []int) []view {
	var order []PartKind
	groups := map[PartKind][]int{}
	for _, i := range idx {
		k := partAt(kinds, i).kind()
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}
	out := make([]view, 0, len(order))
	for _, k := range order {
		out = append(out, joinedView(parts, kinds, groups[k]))
	}
	return out
}

// joinedView returns one view of the parts idx, joined by segmentSeparator.
// Its class is tool_result only when every part is in that class.
func joinedView(parts []string, kinds []Part, idx []int) view {
	var b strings.Builder
	var v view
	for n, i := range idx {
		if n > 0 {
			b.WriteString(segmentSeparator)
		}
		start := b.Len()
		b.WriteString(parts[i])
		v.segs = append(v.segs, seg{part: i, viewStart: start, viewEnd: b.Len()})
		c := partAt(kinds, i).viewClass()
		switch {
		case n == 0:
			v.class = c
		case v.class != c:
			v.class = PartUserTurn
		}
	}
	v.text = b.String()
	return v
}

// partViews returns one view per part.
func partViews(parts []string, kinds []Part, idx []int) []view {
	out := make([]view, 0, len(idx))
	for _, i := range idx {
		out = append(out, view{text: parts[i], segs: []seg{{part: i, viewEnd: len(parts[i])}}, class: partAt(kinds, i).viewClass()})
	}
	return out
}

// runeCost is the UTF-16 length of r.
func runeCost(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

// textCost is the UTF-16 length of s.
func textCost(s string) int {
	n := 0
	for _, r := range s {
		n += runeCost(r)
	}
	return n
}

// splitText splits s into ranges of at most limit UTF-16 code units. A range
// never splits a character. When a white space is in the last splitLookback
// bytes of a full range, the range ends after it, so a word stays whole.
func splitText(s string, limit int) []bound {
	var out []bound
	start, cost, space := 0, 0, -1
	for i, r := range s {
		c := runeCost(r)
		if cost+c > limit && i > start {
			cut := i
			if space > start && i-space <= splitLookback {
				cut = space
			}
			out = append(out, bound{start: start, end: cut})
			start, cost, space = cut, textCost(s[cut:i]), -1
		}
		cost += c
		if unicode.IsSpace(r) {
			space = i + utf8.RuneLen(r)
		}
	}
	return append(out, bound{start: start, end: len(s)})
}

// unitViews packs the parts idx into units of at most limit UTF-16 code
// units. It returns the newest maxDetectorCalls units, and partial when it
// dropped older ones. An empty part needs no unit.
func unitViews(parts []string, kinds []Part, idx []int, limit int) (views []view, partial bool) {
	sepCost := textCost(segmentSeparator)
	var (
		b       strings.Builder
		cur     *view
		curCost int
	)
	flush := func() {
		if cur != nil {
			cur.text = b.String()
			views = append(views, *cur)
			cur, curCost = nil, 0
			b.Reset()
		}
	}
	for _, i := range idx {
		text := parts[i]
		if text == "" {
			continue
		}
		t := partAt(kinds, i).viewClass()
		cost := textCost(text)
		if cost > limit {
			flush()
			for _, r := range splitText(text, limit) {
				views = append(views, view{text: text[r.start:r.end], segs: []seg{{part: i, partStart: r.start, viewEnd: r.end - r.start}}, class: t})
			}
			continue
		}
		if cur != nil && (cur.class != t || curCost+sepCost+cost > limit) {
			flush()
		}
		if cur == nil {
			cur = &view{class: t}
		} else {
			b.WriteString(segmentSeparator)
			curCost += sepCost
		}
		start := b.Len()
		b.WriteString(text)
		cur.segs = append(cur.segs, seg{part: i, viewStart: start, viewEnd: b.Len()})
		curCost += cost
	}
	flush()
	if len(views) > maxDetectorCalls {
		return views[len(views)-maxDetectorCalls:], true
	}
	return views, false
}

// seamViews returns a seam view for every two adjacent parts of idx in one
// view class: the last window bytes before their boundary and the first
// window bytes after it, each side filled from as many adjacent parts of
// the class as it takes.
func seamViews(parts []string, kinds []Part, idx []int, window int) []view {
	var out []view
	for n := 1; n < len(idx); n++ {
		a, b := idx[n-1], idx[n]
		class := partAt(kinds, a).viewClass()
		if class != partAt(kinds, b).viewClass() || parts[a] == "" || parts[b] == "" {
			continue
		}
		type piece struct{ part, start, end int }
		// Before the boundary, newest first, then put in order.
		var left []piece
		for k, room := n-1, window; k >= 0 && room > 0 && partAt(kinds, idx[k]).viewClass() == class; k-- {
			t := parts[idx[k]]
			start := runeStartAtOrAfter(t, max(0, len(t)-room))
			left = append(left, piece{idx[k], start, len(t)})
			room -= len(t) - start
		}
		slices.Reverse(left)
		var right []piece
		for k, room := n, window; k < len(idx) && room > 0 && partAt(kinds, idx[k]).viewClass() == class; k++ {
			t := parts[idx[k]]
			end := runeStartAtOrBefore(t, min(len(t), room))
			right = append(right, piece{idx[k], 0, end})
			room -= end
		}
		var b2 strings.Builder
		v := view{class: class, seam: true, seamLeft: a}
		for _, pc := range append(left, right...) {
			if pc.end <= pc.start {
				continue
			}
			if b2.Len() > 0 {
				b2.WriteString(segmentSeparator)
			}
			start := b2.Len()
			b2.WriteString(parts[pc.part][pc.start:pc.end])
			v.segs = append(v.segs, seg{part: pc.part, partStart: pc.start, viewStart: start, viewEnd: b2.Len()})
		}
		v.text = b2.String()
		out = append(out, v)
	}
	return out
}

// crossing keeps the findings of a seam view that cross parts and start in
// the part before its boundary: a finding over three parts is kept by the
// first seam it crosses only.
func (v *view) crossing(findings []Finding) []Finding {
	if !v.seam {
		return findings
	}
	out := findings[:0:0]
	for _, f := range findings {
		if s := v.spans(f); len(s) > 1 && s[0].part == v.seamLeft {
			out = append(out, f)
		}
	}
	return out
}

// detectorViews returns the views that d reads for the parts scan. all is
// every part d reads (scan and the parts whose result a cache holds): a
// seamReader reads the boundaries of all of them.
func detectorViews(d *Detector, parts []string, kinds []Part, scan, all []int) (views []view, partial bool) {
	if br, ok := d.impl.(boundedReader); ok {
		return unitViews(parts, kinds, scan, br.textLimit())
	}
	if sr, ok := d.impl.(seamReader); ok {
		limit := partLimit(d)
		for _, i := range scan {
			if limit > 0 && len(parts[i]) > limit {
				partial = true
			}
		}
		return append(partViews(parts, kinds, scan), seamViews(parts, kinds, all, sr.seamWindow())...), partial
	}
	if _, ok := d.impl.(segmentLocal); ok {
		return partViews(parts, kinds, scan), false
	}
	return joinedViews(parts, kinds, scan), false
}

// detectViews runs d on every view, at most detectorConcurrency calls at a
// time, and returns the findings of each view in view order. The first error
// cancels the calls that remain.
func (p *Pipeline) detectViews(ctx context.Context, d *Detector, views []view) ([][]Finding, error) {
	call := func(ctx context.Context, v *view) ([]Finding, error) {
		if tr, ok := d.impl.(toolResultReader); ok && v.document() {
			return tr.detectToolResults(ctx, p.Env, p.Stage, v.text)
		}
		return d.impl.detect(ctx, p.Env, p.Stage, v.text)
	}
	out := make([][]Finding, len(views))
	if len(views) == 1 {
		f, err := call(ctx, &views[0])
		out[0] = f
		return out, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
	)
	fail := func(err error) {
		once.Do(func() { firstErr = err; cancel() })
	}
	sem := make(chan struct{}, detectorConcurrency)
launch:
	for i := range views {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			fail(fmt.Errorf("%w: timeout", errAdapter))
			break launch
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			f, err := call(ctx, &views[i])
			if err != nil {
				fail(err)
				return
			}
			out[i] = f
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}
