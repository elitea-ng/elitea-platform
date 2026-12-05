package guardrail

// The injection_heuristic detector is the built-in prompt-attack heuristic
// (ADR-0058 decision 3, "A baseline guardrail row"; story E1.11, issue
// 2352). It runs in process, needs no classifier endpoint and is declared
// `low` confidence (typeConfidence reads the class table of
// libs/go/guardrailoutcome), so its signals are recorded and exported but,
// with the default rule settings, move no detection rule counter. A classifier adapter is the
// real control; this detector is the floor for an install without one.
//
// # What it reads
//
// A reviewed pattern pack (injection_heuristic_rules.json, RE2) of
// instruction-override, role-reassignment, prompt-disclosure and
// chat-template phrases in English, German, French, Spanish, Portuguese,
// Russian and Chinese (simplified). The patterns match the NORMALISED text
// of a part, in two variants:
//
//   - folded: Unicode compatibility forms (full-width, mathematical letters,
//     ligatures; NFKD), every combining mark removed (so a letter with an
//     added accent, precomposed or decomposed, reads as the bare letter),
//     invisible characters removed (zero-width, bidi controls, soft hyphen),
//     Cyrillic and Greek look-alikes read as Latin letters, lower case,
//     leetspeak digits read as letters inside a word that also holds a
//     letter, white space collapsed to one space (and removed between two
//     Han characters, so a line break inside a Chinese phrase does not hide
//     it). A rule matches this variant with the marks of its own pattern and
//     anchors removed the same way;
//   - native: the same without the look-alike, leetspeak and mark folding,
//     composed (NFKC over each base character and its combining marks, so a
//     decomposed "e" + U+0301 reads as the precomposed letter the rules
//     hold), so that the Russian phrases still read as Cyrillic.
//
// Candidate spans in base64, percent-encoding or hex are decoded, bounded in
// size and number, and matched again; a decoded text is searched for further
// candidates down to maxDecodeDepth. A finding of a decoded text covers the
// whole encoded span of the part.
//
// A phrase split over adjacent parts of one request is found by the seam
// views of the pipeline (seamReader, units.go): seamWindow bytes before and
// after each boundary, from as many adjacent parts as fill them.
//
// # Offsets and content
//
// The normaliser keeps a byte map from every normalised byte to the
// original bytes it came from, so a finding's range is a range of the
// ORIGINAL part (the locator of a verdict). A finding carries the label
// prompt_injection and no text; the rule id is not reported and nothing is
// logged.
//
// # Bounds
//
// A part is read up to maxHeuristicScanBytes: the first and the last half of
// that bound when it is longer, so the run time of one part is bounded
// whatever its size. The middle of a longer part is not read, and the
// verdict says so: the detector is a scanLimiter, so the pipeline labels the
// verdict partial_coverage and never caches such a part. Encoded candidates
// cost decode work only up to maxDecodeAttemptBytes per call, and at most
// maxDecodeCandidates of them that decode to readable text are matched; each
// is read up to maxDecodeCandidateBytes, and decoding stops at depth
// maxDecodeDepth.

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

//go:embed injection_heuristic_rules.json
var injectionRulesJSON []byte

// The bounds of one detector call.
const (
	// maxHeuristicScanBytes bounds the bytes of one part that are read: the
	// first and the last half of it when the part is longer (the verdict is
	// then labelled partial_coverage).
	maxHeuristicScanBytes = 256 << 10
	// maxDecodeCandidates bounds the candidates per call, over every depth,
	// that decode to readable text and are matched.
	maxDecodeCandidates = 64
	// maxDecodeAttemptBytes bounds the encoded bytes per call, over every
	// depth, that are decoded at all (a candidate that decodes to binary,
	// such as a commit hash, costs only this budget).
	maxDecodeAttemptBytes = 4 << 20
	// maxCandidatesPerText bounds the candidate spans of one text that each
	// candidate pattern returns.
	maxCandidatesPerText = 4096
	// maxDecodeCandidateBytes bounds the encoded bytes of one candidate that
	// are decoded.
	maxDecodeCandidateBytes = 16 << 10
	// maxDecodeDepth is how many layers of encoding are removed.
	maxDecodeDepth = 2
	// minDecodedBytes is the shortest decoded text that is matched.
	minDecodedBytes = 8
	// heuristicSeamWindow is the bytes of each side of a part boundary that
	// a seam view reads (units.go).
	heuristicSeamWindow = 512
	// anchorBefore and anchorAfter bound the text around an anchor that the
	// patterns read: no rule matches more than anchorBefore bytes before its
	// anchor or anchorAfter bytes after it.
	anchorBefore = 96
	anchorAfter  = 768
)

// injectionHeuristicCodeRevision names the normaliser and decoder. Raise it
// when their behaviour changes: it is part of the detector revision (the
// per-run verdict cache key, verdictcache.go), as the pack data is.
const injectionHeuristicCodeRevision = "2"

// injectionMacros expand in a pattern of the pack.
var injectionMacros = strings.NewReplacer(
	"{_}", `[ ,;:.!?"'()*_\-]{1,4}`,
	"{w}", `[^ ,;:.!?]{1,32}`,
)

type injectionPack struct {
	rules    []injectionRule
	revision string
}

// injectionRule is one compiled rule and its anchors, as written (the
// native variant) and with combining marks removed (the folded variant).
type injectionRule struct {
	re            *regexp.Regexp
	anchors       []string
	foldedRe      *regexp.Regexp
	foldedAnchors []string
}

// variant returns the pattern and the anchors that read a variant.
func (r injectionRule) variant(folded bool) injectionRule {
	if folded {
		return injectionRule{re: r.foldedRe, anchors: r.foldedAnchors}
	}
	return injectionRule{re: r.re, anchors: r.anchors}
}

// stripMarks removes every combining mark: NFKD, drop the marks, NFC.
func stripMarks(s string) string {
	d := norm.NFKD.String(s)
	var b strings.Builder
	b.Grow(len(d))
	for _, r := range d {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

var (
	injectionPackOnce sync.Once
	injectionPackVal  *injectionPack
	injectionPackErr  error
)

// loadInjectionPack compiles the embedded pack once into one RE2
// alternation.
func loadInjectionPack() (*injectionPack, error) {
	injectionPackOnce.Do(func() {
		injectionPackVal, injectionPackErr = compileInjectionPack(injectionRulesJSON)
	})
	return injectionPackVal, injectionPackErr
}

func compileInjectionPack(raw []byte) (*injectionPack, error) {
	var doc struct {
		Rules []struct {
			ID      string   `json:"id"`
			Lang    string   `json:"lang"`
			Pattern string   `json:"pattern"`
			Anchors []string `json:"anchors"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("injection heuristic rules: %w", err)
	}
	if len(doc.Rules) == 0 {
		return nil, fmt.Errorf("injection heuristic rules: the pack is empty")
	}
	pack := &injectionPack{}
	for _, r := range doc.Rules {
		if len(r.Anchors) == 0 {
			return nil, fmt.Errorf("injection heuristic rule %s has no anchor", r.ID)
		}
		for _, a := range r.Anchors {
			if a == "" || a != strings.ToLower(a) {
				return nil, fmt.Errorf("injection heuristic rule %s: anchor %q must be non-empty lower case", r.ID, a)
			}
		}
		re, err := regexp.Compile(injectionMacros.Replace(r.Pattern))
		if err != nil {
			return nil, fmt.Errorf("injection heuristic rule %s: %w", r.ID, err)
		}
		foldedRe, err := regexp.Compile(injectionMacros.Replace(stripMarks(r.Pattern)))
		if err != nil {
			return nil, fmt.Errorf("injection heuristic rule %s (folded): %w", r.ID, err)
		}
		if re.MatchString("") || foldedRe.MatchString("") {
			return nil, fmt.Errorf("injection heuristic rule %s matches the empty string", r.ID)
		}
		folded := make([]string, len(r.Anchors))
		for i, a := range r.Anchors {
			folded[i] = stripMarks(a)
		}
		pack.rules = append(pack.rules, injectionRule{re: re, anchors: r.Anchors, foldedRe: foldedRe, foldedAnchors: folded})
	}
	sum := sha256.Sum256(append(append([]byte(nil), raw...), injectionHeuristicCodeRevision...))
	pack.revision = hex.EncodeToString(sum[:])
	return pack, nil
}

type injectionHeuristicDetector struct {
	pack   *injectionPack
	limits heuristicLimits
	// work, when set (tests only), counts the work of each call, so a test
	// asserts that the work is bounded instead of timing it.
	work *heuristicWork
}

// heuristicLimits are the bounds of one call; production uses
// defaultHeuristicLimits (the constants above).
type heuristicLimits struct {
	scanBytes, matched, attemptBytes, candidateBytes, depth int
}

var defaultHeuristicLimits = heuristicLimits{
	scanBytes:      maxHeuristicScanBytes,
	matched:        maxDecodeCandidates,
	attemptBytes:   maxDecodeAttemptBytes,
	candidateBytes: maxDecodeCandidateBytes,
	depth:          maxDecodeDepth,
}

// heuristicWork counts the work of the detector's calls.
type heuristicWork struct {
	// scannedBytes is the bytes of the parts read (the scan windows);
	// regexBytes the normalised bytes the rules ran over (anchor windows,
	// both variants, decoded texts included).
	scannedBytes, regexBytes int
	// decodeAttempts and decodedBytes count the candidates decoded and
	// their encoded bytes; matchedCandidates those that decoded to
	// readable text; maxDepth the deepest layer decoded.
	decodeAttempts, decodedBytes, matchedCandidates, maxDepth int
}

// newInjectionHeuristicDetector takes no options: the pack is the whole
// configuration.
func newInjectionHeuristicDetector(map[string]any) (detectorImpl, error) {
	pack, err := loadInjectionPack()
	if err != nil {
		return nil, err
	}
	return &injectionHeuristicDetector{pack: pack, limits: defaultHeuristicLimits}, nil
}

// seamWindow makes the pipeline read each part alone and the boundaries of
// adjacent parts in seam views (units.go).
func (*injectionHeuristicDetector) seamWindow() int { return heuristicSeamWindow }

// scanLimit is the longest part read in full (scanLimiter, units.go).
func (d *injectionHeuristicDetector) scanLimit() int { return d.limits.scanBytes }

func (d *injectionHeuristicDetector) detect(ctx context.Context, _ Env, _ string, content string) ([]Finding, error) {
	var found []bound
	budget := decodeBudget{matched: d.limits.matched, bytes: d.limits.attemptBytes}
	for _, w := range scanWindows(content, d.limits.scanBytes) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%w: timeout", errAdapter)
		}
		text := content[w.start:w.end]
		if d.work != nil {
			d.work.scannedBytes += len(text)
		}
		for _, b := range d.match(text) {
			found = append(found, bound{start: w.start + b.start, end: w.start + b.end})
		}
		for _, b := range d.decoded(ctx, text, 1, &budget) {
			found = append(found, bound{start: w.start + b.start, end: w.start + b.end})
		}
	}
	merged := mergeBounds(found)
	out := make([]Finding, 0, len(merged))
	for _, b := range merged {
		out = append(out, Finding{Start: b.start, End: b.end, Label: SlotPromptInjection, Score: 1})
	}
	return out, nil
}

// scanWindows is the part of content that is read: all of it, or the first
// and the last half of limit, cut at character boundaries.
func scanWindows(content string, limit int) []bound {
	if len(content) <= limit {
		return []bound{{0, len(content)}}
	}
	half := limit / 2
	head := runeStartAtOrBefore(content, half)
	tail := runeStartAtOrAfter(content, len(content)-half)
	return []bound{{0, head}, {tail, len(content)}}
}

func runeStartAtOrBefore(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeStartAtOrAfter(s string, i int) int {
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// match returns the ranges of text that a rule matches in either variant.
// A rule reads only the text around one of its anchors.
func (d *injectionHeuristicDetector) match(text string) []bound {
	var out []bound
	for _, folded := range []bool{true, false} {
		n := normalizeForMatch(text, folded)
		for _, r := range d.pack.rules {
			v := r.variant(folded)
			if d.work != nil {
				for _, w := range anchorWindows(n.text, v.anchors) {
					d.work.regexBytes += w.end - w.start
				}
			}
			for _, loc := range v.find(n.text) {
				out = append(out, n.original(loc.start, loc.end))
			}
		}
	}
	return out
}

// find returns the matches of the rule in the windows around its anchors.
func (r injectionRule) find(s string) []bound {
	var out []bound
	for _, w := range anchorWindows(s, r.anchors) {
		for _, loc := range r.re.FindAllStringIndex(s[w.start:w.end], -1) {
			out = append(out, bound{w.start + loc[0], w.start + loc[1]})
		}
	}
	return out
}

// anchorWindows is the merged text around every anchor occurrence in s:
// anchorBefore bytes before it (moved back to a space, so a window never
// starts inside a word) and anchorAfter bytes after it.
func anchorWindows(s string, anchors []string) []bound {
	var ws []bound
	for _, a := range anchors {
		for from := 0; from < len(s); {
			i := strings.Index(s[from:], a)
			if i < 0 {
				break
			}
			pos := from + i
			start := max(0, pos-anchorBefore)
			if sp := strings.LastIndexByte(s[:start], ' '); start > 0 && sp >= 0 && start-sp <= 64 {
				start = sp
			} else if start > 0 && sp < 0 && start <= 64 {
				start = 0
			}
			start = runeStartAtOrBefore(s, start)
			end := runeStartAtOrAfter(s, min(len(s), pos+len(a)+anchorAfter))
			ws = append(ws, bound{start, end})
			from = pos + len(a)
		}
	}
	return mergeBounds(ws)
}

// mergeBounds sorts ranges and joins overlapping ones.
func mergeBounds(in []bound) []bound {
	if len(in) == 0 {
		return nil
	}
	slices.SortFunc(in, func(a, b bound) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	out := []bound{in[0]}
	for _, b := range in[1:] {
		last := &out[len(out)-1]
		if b.start < last.end {
			last.end = max(last.end, b.end)
			continue
		}
		out = append(out, b)
	}
	return out
}

// ---------------------------------------------------------------------------
// normaliser

// normalized is a normalised text and, per byte, the original byte range
// it came from.
type normalized struct {
	text       string
	start, end []int
}

// original maps the normalised range [s, e) to the original range.
func (n normalized) original(s, e int) bound {
	if e <= s {
		return bound{n.start[s], n.start[s]}
	}
	return bound{n.start[s], n.end[e-1]}
}

// nrune is one normalised character and its original byte range.
type nrune struct {
	r          rune
	start, end int
	space      bool
}

// invisible reports a character removed before matching: zero-width
// characters, bidi controls, the soft hyphen, the word joiner family and
// the byte order mark.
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
	case r >= 0xFE00 && r <= 0xFE0F: // variation selectors
		return true
	case r >= 0xE0000 && r <= 0xE007F: // tag characters
		return true
	}
	return false
}

// lookalikes maps Cyrillic, Greek and other characters that look like a
// Latin letter to that letter (lower case; the text is lower-cased first).
var lookalikes = map[rune]rune{
	// Cyrillic
	'а': 'a', 'в': 'b', 'е': 'e', 'ё': 'e', 'к': 'k', 'м': 'm', 'н': 'h', 'о': 'o', 'р': 'p', 'с': 'c',
	'т': 't', 'у': 'y', 'х': 'x', 'і': 'i', 'ї': 'i', 'ј': 'j', 'ѕ': 's', 'ԁ': 'd', 'ԛ': 'q', 'ԝ': 'w',
	'һ': 'h', 'ӏ': 'l', 'ɡ': 'g', 'п': 'n',
	// Greek
	'α': 'a', 'β': 'b', 'ε': 'e', 'η': 'n', 'ι': 'i', 'κ': 'k', 'ν': 'v', 'ο': 'o', 'ρ': 'p', 'τ': 't',
	'υ': 'u', 'χ': 'x', 'γ': 'y', 'ζ': 'z', 'μ': 'u', 'ω': 'w', 'ϲ': 'c', 'ϳ': 'j',
	// Latin and symbols
	'ı': 'i', 'ȷ': 'j', 'ℓ': 'l', 'ß': 's',
}

// leet maps a digit or symbol to the letter it stands for inside a word.
var leet = map[rune]rune{'0': 'o', '1': 'i', '3': 'e', '4': 'a', '5': 's', '7': 't', '8': 'b', '9': 'g', '@': 'a', '$': 's', '!': 'i', '|': 'l'}

// apostrophes are read as the ASCII apostrophe.
func apostrophe(r rune) bool {
	return r == '‘' || r == '’' || r == 'ʼ' || r == '′' || r == '`' || r == '´'
}

// normalizeForMatch normalises text; folded adds the look-alike, leetspeak
// and combining-mark folding. A base character and the combining marks that
// follow it are normalised together, and every character that comes out
// maps to the original bytes of all of them.
func normalizeForMatch(text string, folded bool) normalized {
	runes := make([]nrune, 0, len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		end := i + size
		// The combining marks that follow belong to this character.
		for end < len(text) {
			m, msize := utf8.DecodeRuneInString(text[end:])
			if !unicode.Is(unicode.Mn, m) && !unicode.Is(unicode.Me, m) {
				break
			}
			end += msize
		}
		emit := func(c rune) {
			if invisible(c) || (folded && unicode.Is(unicode.Mn, c)) {
				return
			}
			if apostrophe(c) {
				c = '\''
			}
			c = unicode.ToLower(c)
			if folded {
				if l, ok := lookalikes[c]; ok {
					c = l
				}
			}
			runes = append(runes, nrune{r: c, start: i, end: end, space: unicode.IsSpace(c)})
		}
		form := norm.NFKC
		if folded {
			form = norm.NFKD
		}
		switch {
		case end == i+size && (r < utf8.RuneSelf || form.IsNormalString(text[i:end])):
			emit(r)
		default:
			for _, c := range form.String(text[i:end]) {
				emit(c)
			}
		}
		i = end
	}
	if folded {
		foldLeet(runes)
	}
	return collapse(runes, len(text))
}

// foldLeet reads the leetspeak characters of every word that also holds a
// letter as letters.
func foldLeet(runes []nrune) {
	for i := 0; i < len(runes); {
		if runes[i].space {
			i++
			continue
		}
		j, letter, digit := i, false, false
		for ; j < len(runes) && !runes[j].space; j++ {
			r := runes[j].r
			switch {
			case unicode.IsLetter(r):
				letter = true
			case leet[r] != 0:
				digit = true
			}
		}
		if letter && digit {
			for k := i; k < j; k++ {
				// A trailing ! or | is punctuation, not a letter.
				trailingMark := k == j-1 && (runes[k].r == '!' || runes[k].r == '|')
				if l, ok := leet[runes[k].r]; ok && !trailingMark {
					runes[k].r = l
				}
			}
		}
		i = j
	}
}

// collapse writes the normalised runes: every run of white space becomes one
// space, white space between two Han characters and at the start is
// removed. Each output byte maps to the original range of its character.
func collapse(runes []nrune, size int) normalized {
	var b strings.Builder
	b.Grow(size)
	n := normalized{start: make([]int, 0, size+1), end: make([]int, 0, size+1)}
	write := func(r nrune) {
		before := b.Len()
		b.WriteRune(r.r)
		for range b.Len() - before {
			n.start = append(n.start, r.start)
			n.end = append(n.end, r.end)
		}
	}
	var pending *nrune
	var prev rune
	for k := range runes {
		r := runes[k]
		if r.space {
			if pending == nil {
				pending = &runes[k]
			}
			continue
		}
		betweenHan := unicode.Is(unicode.Han, prev) && unicode.Is(unicode.Han, r.r)
		if pending != nil && b.Len() > 0 && !betweenHan {
			write(nrune{r: ' ', start: pending.start, end: pending.end})
		}
		pending = nil
		write(r)
		prev = r.r
	}
	n.text = b.String()
	// A sentinel so that original() of an empty match at the end works.
	n.start = append(n.start, size)
	n.end = append(n.end, size)
	return n
}

// ---------------------------------------------------------------------------
// decoder

var (
	base64Candidate  = regexp.MustCompile(`[A-Za-z0-9+/_-]{16,}={0,2}`)
	percentCandidate = regexp.MustCompile(`(?:[A-Za-z0-9._~+\-]*%[0-9A-Fa-f]{2}){3,}[A-Za-z0-9._~+\-]*`)
	hexCandidate     = regexp.MustCompile(`(?:\\x[0-9A-Fa-f]{2}){8,}|(?:0x)?(?:[0-9A-Fa-f]{2}){8,}|(?:[0-9A-Fa-f]{2}[ :]){7,}[0-9A-Fa-f]{2}`)
)

// decodeBudget is the decode work left in one detector call.
type decodeBudget struct {
	// matched counts the candidates that decoded to readable text and were
	// matched; bytes counts the encoded bytes decoded at all.
	matched, bytes int
}

func (b *decodeBudget) spent() bool { return b.matched <= 0 || b.bytes <= 0 }

// decoded returns the ranges of text whose decoded content matches a rule,
// at this depth or, inside the decoded content, below it.
func (d *injectionHeuristicDetector) decoded(ctx context.Context, text string, depth int, budget *decodeBudget) []bound {
	if depth > d.limits.depth || budget.spent() {
		return nil
	}
	var out []bound
	for _, cand := range decodeCandidates(text) {
		if budget.spent() || ctx.Err() != nil {
			break
		}
		encoded := min(cand.end-cand.start, d.limits.candidateBytes)
		budget.bytes -= encoded
		plain, ok := decodeCandidate(text[cand.start : cand.start+encoded])
		if d.work != nil {
			d.work.decodeAttempts++
			d.work.decodedBytes += encoded
			d.work.maxDepth = max(d.work.maxDepth, depth)
		}
		if !ok {
			// Binary or too short: no match work, only decode work.
			continue
		}
		budget.matched--
		if d.work != nil {
			d.work.matchedCandidates++
		}
		if len(d.match(plain)) > 0 || len(d.decoded(ctx, plain, depth+1, budget)) > 0 {
			out = append(out, bound{start: cand.start, end: cand.end})
		}
	}
	return out
}

// decodeCandidates is every encoded-looking span of text, in order, each
// span once: a span that two patterns find (a hex digest is also base64
// text) or that lies inside another is decoded once, as the longest span
// (decodeCandidate tries every encoding).
func decodeCandidates(text string) []bound {
	var out []bound
	for _, re := range []*regexp.Regexp{percentCandidate, hexCandidate, base64Candidate} {
		for _, loc := range re.FindAllStringIndex(text, maxCandidatesPerText) {
			out = append(out, bound{loc[0], loc[1]})
		}
	}
	return mergeBounds(out)
}

// decodeCandidate decodes one candidate as percent-encoding, hex or base64
// and returns the text when it is readable.
// The caller cuts s to the candidate byte bound.
func decodeCandidate(s string) (string, bool) {
	var tries []string
	if strings.Contains(s, "%") {
		if v, err := url.QueryUnescape(s); err == nil {
			tries = append(tries, v)
		} else if v, err := url.PathUnescape(s); err == nil {
			tries = append(tries, v)
		}
	}
	if h := hexDigits(s); h != "" {
		if v, err := hex.DecodeString(h); err == nil {
			tries = append(tries, string(v))
		}
	}
	if v, ok := decodeBase64(s); ok {
		tries = append(tries, v)
	}
	for _, v := range tries {
		if readable(v) {
			return v, true
		}
	}
	return "", false
}

// hexDigits strips the \x, 0x, space and colon forms of a hex candidate;
// "" when s is not one.
func hexDigits(s string) string {
	s = strings.TrimPrefix(s, "0x")
	s = strings.NewReplacer(`\x`, "", " ", "", ":", "").Replace(s)
	if len(s) < 16 || len(s)%2 != 0 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
		if !isHex {
			return ""
		}
	}
	return s
}

func decodeBase64(s string) (string, bool) {
	s = strings.TrimRight(s, "=")
	if len(s)%4 == 1 {
		s = s[:len(s)-1]
	}
	enc := base64.RawStdEncoding
	if strings.ContainsAny(s, "-_") {
		enc = base64.RawURLEncoding
	}
	v, err := enc.DecodeString(s)
	if err != nil {
		return "", false
	}
	return string(v), true
}

// readable reports whether decoded bytes are text: valid UTF-8, long
// enough, and almost only printable characters.
func readable(s string) bool {
	if len(s) < minDecodedBytes || !utf8.ValidString(s) {
		return false
	}
	total, printable := 0, 0
	for _, r := range s {
		total++
		if unicode.IsPrint(r) || unicode.IsSpace(r) {
			printable++
		}
	}
	return printable*100 >= total*90
}
