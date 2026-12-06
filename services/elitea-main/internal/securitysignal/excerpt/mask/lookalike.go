package mask

// The look-alike fold (ADR-0058, issue 3295): a port of the LLM gateway's
// fold (services/elitea-llm-gateway/internal/guardrail/lookalike.go), so the
// masker masks every value the gateway reports. A value typed in full-width
// forms ("＋４４ ２０ …", "jane＠corp.io") or split by zero-width characters
// is read the way a person sees it:
//
//   - a full-width form U+FF01..U+FF5E is read as its ASCII character (the
//     NFKC mapping of that block), and the ideographic space U+3000 as a
//     space;
//   - an invisible character (zero-width, bidi control, soft hyphen, word
//     joiner, variation selector, tag) and every other format character
//     (Unicode category Cf, a fixed Unicode 15.0 table) is dropped.
//
// Nothing else changes (no case folding). Each pass reads the text as
// written and, when the fold changes it, the folded copy too; a finding of
// the folded copy is mapped back to the original bytes, so the whole value,
// its look-alike characters included, becomes the token. Where it overlaps
// a finding read as written, the mask covers both (the gateway reports the
// one read as written; the masker may mask more, never less, and the shared
// case file records the difference with `masked`). A mapped range starts and ends on a rune boundary; one that runs
// to the end of the folded copy runs to the end of the text. The set of
// characters the fold changes is pinned against the gateway's by
// services/elitea-llm-gateway/internal/guardrail/testdata/lookalike_fold_set.json.
//
// Bounds: the fold is one pass, the folded copy is never longer than the
// text, the map holds at most one segment per changed character plus one per
// copied run, and a pass reads at most twice its input (counted in
// result.scanned). The shared case file pins the fold on both sides.

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// foldSeg maps the folded bytes [f, f+fn) to the original bytes [o, o+on):
// a run copied as it is (fn == on) or one full-width character read as its
// ASCII form (fn == 1, on == 3). A dropped character has no segment.
type foldSeg struct{ f, o, fn, on int }

// foldedText is a folded copy of a text and the map back to the text.
type foldedText struct {
	text string
	segs []foldSeg
}

// foldWidth returns the ASCII form of a full-width character.
func foldWidth(r rune) (byte, bool) {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E:
		return byte(r - 0xFEE0), true
	case r == 0x3000:
		return ' ', true
	}
	return 0, false
}

// formatChars are the format characters (Unicode category Cf as of Unicode
// 15.0) that invisible does not list. The table is fixed, not read from the
// unicode package: the gateway and elitea-main build with Go releases of
// different Unicode versions, and both must drop the same characters
// (testdata/lookalike_fold_set.json pins the set).
var formatChars = [][2]rune{
	{0x0600, 0x0605}, {0x06DD, 0x06DD}, {0x070F, 0x070F}, {0x0890, 0x0891},
	{0x08E2, 0x08E2}, {0x206A, 0x206F}, {0xFFF9, 0xFFFB}, {0x110BD, 0x110BD},
	{0x110CD, 0x110CD}, {0x13430, 0x1343F}, {0x1BCA0, 0x1BCA3}, {0x1D173, 0x1D17A},
}

// foldDrops reports a character the fold removes.
func foldDrops(r rune) bool {
	if invisible(r) {
		return true
	}
	for _, g := range formatChars {
		if r >= g[0] && r <= g[1] {
			return true
		}
	}
	return false
}

// invisible reports a zero-width character, a bidi control, the soft
// hyphen, the word joiner family, the byte order mark, a variation selector
// or a tag character: the gateway's set (injection_heuristic.go).
func invisible(r rune) bool {
	switch {
	case r == 0x00AD, r == 0x034F, r == 0x061C, r == 0x180E, r == 0xFEFF:
		return true
	case r >= 0x200B && r <= 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2060 && r <= 0x2069:
		return true
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	}
	return false
}

// foldLookalikes returns the folded copy of s, or ok=false when the fold
// changes nothing (every ASCII text, most other text).
func foldLookalikes(s string) (foldedText, bool) {
	i := 0
	for i < len(s) && s[i] < utf8.RuneSelf {
		i++
	}
	if i == len(s) {
		return foldedText{}, false
	}
	var b strings.Builder
	var segs []foldSeg
	changed, copyFrom := false, 0
	flush := func(to int) {
		if to > copyFrom {
			segs = append(segs, foldSeg{f: b.Len(), o: copyFrom, fn: to - copyFrom, on: to - copyFrom})
			b.WriteString(s[copyFrom:to])
		}
	}
	for i < len(s) {
		if s[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		a, wide := foldWidth(r)
		if !wide && !foldDrops(r) {
			i += size
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		flush(i)
		if wide {
			segs = append(segs, foldSeg{f: b.Len(), o: i, fn: 1, on: size})
			b.WriteByte(a)
		}
		i += size
		copyFrom = i
	}
	if !changed {
		return foldedText{}, false
	}
	flush(len(s))
	return foldedText{text: b.String(), segs: segs}, true
}

// seg returns the segment that holds the folded byte p.
func (t foldedText) seg(p int) foldSeg {
	k := sort.Search(len(t.segs), func(k int) bool { return t.segs[k].f+t.segs[k].fn > p })
	return t.segs[k]
}

// original maps the non-empty folded range [s, e) to the original bytes.
func (t foldedText) original(s, e int) (int, int) {
	first, last := t.seg(s), t.seg(e-1)
	start, end := first.o, last.o+last.on
	if first.fn == first.on {
		start = first.o + s - first.f
	}
	if last.fn == last.on {
		end = last.o + e - last.f
	}
	return start, end
}
