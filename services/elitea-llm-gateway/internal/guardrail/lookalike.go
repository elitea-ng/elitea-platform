package guardrail

// The look-alike fold of the personal_data and secrets detectors (ADR-0058,
// issue 3295). Both detectors match ASCII patterns, so a value typed in
// full-width forms (common in CJK text: "＋４４ ２０ …", "jane＠corp.io") or
// split by zero-width characters ("4111<U+200B>1111…") would be read as
// plain text. The fold reads such a value the way a person sees it:
//
//   - a full-width form U+FF01..U+FF5E is read as its ASCII character (the
//     NFKC mapping of that block), and the ideographic space U+3000 as a
//     space;
//   - an invisible character (zero-width, bidi control, soft hyphen, word
//     joiner, variation selector, tag; the injection heuristic's set) and
//     every other format character (Unicode category Cf, a fixed Unicode 15.0
//     table) is dropped.
//
// Nothing else changes: no case folding (a secret rule and the IBAN rule are
// case-sensitive) and no other compatibility mapping. A detector runs on the
// text as written and, when the fold changes it, on the folded copy too; a
// finding of the folded copy is mapped back to the original bytes and kept
// unless it overlaps a finding of the same label read as written (the
// reading as written wins).
//
// Offsets: a folded byte maps to the whole original character it came from,
// so a mapped range starts and ends on a rune boundary and never splits a
// character. A dropped character inside a value is inside its range; one
// before or after it is not.
//
// Bounds: the fold is one pass over the text, the folded copy is never
// longer than the text (a full-width form is 3 bytes in, 1 out), and the map
// holds one segment per changed character plus one per copied run between
// them. The detectors' work at most doubles, and only for a text that holds
// a character the fold changes.
//
// Confidence: a folded finding has the confidence of the same finding read
// as written. ADR-0058 (the signal.confidence row, decision 9) declares
// confidence by what validates the match, and a folded value passes the same
// check; a lower confidence would also drop an obfuscated secret below the
// medium threshold the high-severity alert and the default notification
// route use (owner decision on issue 3295).
//
// elitea-main's excerpt masker (internal/securitysignal/excerpt/mask) holds
// the same fold; testdata/personal_data_cases.json pins both detectors, and
// testdata/lookalike_fold_set.json pins the set of characters the fold
// changes on both sides (TestFoldSetMatchesTheSharedFile).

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

// withLookalikes runs detect on content and, when the fold changes it, on
// the folded copy; see the file comment. A finding read as written wins: a
// folded finding that overlaps a finding of the same label read as written
// is dropped, so an invisible character between a word and a value never
// widens the value over the word ("see<U+200B>jane@corp.io" stays
// "jane@corp.io"). A folded finding that runs to the end of the folded text
// runs to the end of content, over trailing dropped characters, so a match
// that is still open at the end of a text stays open (stream.go, maskRest).
// When the fold changes the text, the result is in text order.
func withLookalikes(content string, detect func(string) []Finding) []Finding {
	out := detect(content)
	ft, ok := foldLookalikes(content)
	if !ok {
		return out
	}
	plain := len(out)
	for _, f := range detect(ft.text) {
		if f.End <= f.Start || f.Start < 0 || f.End > len(ft.text) {
			continue
		}
		atEnd := f.End == len(ft.text)
		f.Start, f.End = ft.original(f.Start, f.End)
		if atEnd {
			f.End = len(content)
		}
		if !overlapsLabel(out[:plain], f) {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// overlapsLabel reports whether f overlaps a finding with the same label.
func overlapsLabel(found []Finding, f Finding) bool {
	for _, g := range found {
		if g.Label == f.Label && f.Start < g.End && g.Start < f.End {
			return true
		}
	}
	return false
}
