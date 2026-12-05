package guardrail

// The injection_heuristic detector is the built-in prompt-attack heuristic
// (ADR-0058 decision 3, "A baseline guardrail row"; story E1.11, issue
// 2352). It runs in process, needs no classifier endpoint and is declared
// `low` confidence (typeConfidence reads the class table of
// libs/go/guardrailoutcome), so its signals are recorded and shown but feed
// no rule, alert or default notification route. A classifier adapter is the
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
//     ligatures; NFKC), invisible characters removed (zero-width, bidi
//     controls, soft hyphen), Cyrillic and Greek look-alikes read as Latin
//     letters, lower case, leetspeak digits read as letters inside a word
//     that also holds a letter, white space collapsed to one space (and
//     removed between two Han characters, so a line break inside a Chinese
//     phrase does not hide it);
//   - native: the same without the look-alike and leetspeak folding, so that
//     the Russian phrases still read as Cyrillic.
//
// Candidate spans in base64, percent-encoding or hex are decoded, bounded in
// size and number, and matched again; a decoded text is searched for further
// candidates down to maxDecodeDepth. A finding of a decoded text covers the
// whole encoded span of the part.
//
// A phrase split over two adjacent parts of one request is found by the
// seam views of the pipeline (seamReader, units.go): the end of one part and
// the start of the next, seamWindow bytes each, read together.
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
// that bound when it is longer (the middle of a very large part is not
// read), so the run time of one part is bounded whatever its size. At most
// maxDecodeCandidates candidates are decoded per call, each up to
// maxDecodeCandidateBytes, and decoding stops at depth maxDecodeDepth.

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
	// first and the last half of it when the part is longer.
	maxHeuristicScanBytes = 64 << 10
	// maxDecodeCandidates bounds the encoded candidates decoded per call,
	// over every depth.
	maxDecodeCandidates = 64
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
const injectionHeuristicCodeRevision = "1"

// injectionMacros expand in a pattern of the pack.
var injectionMacros = strings.NewReplacer(
	"{_}", `[ ,;:.!?"'()*_\-]{1,4}`,
	"{w}", `[^ ,;:.!?]{1,32}`,
)

type injectionPack struct {
	rules    []injectionRule
	revision string
}

// injectionRule is one compiled rule and its anchors.
type injectionRule struct {
	re      *regexp.Regexp
	anchors []string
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
			ID      string `json:"id"`
			Lang    string `json:"lang"`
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
		if re.MatchString("") {
			return nil, fmt.Errorf("injection heuristic rule %s matches the empty string", r.ID)
		}
		pack.rules = append(pack.rules, injectionRule{re: re, anchors: r.Anchors})
	}
	sum := sha256.Sum256(append(append([]byte(nil), raw...), injectionHeuristicCodeRevision...))
	pack.revision = hex.EncodeToString(sum[:])
	return pack, nil
}

type injectionHeuristicDetector struct {
	pack *injectionPack
}

// newInjectionHeuristicDetector takes no options: the pack is the whole
// configuration.
func newInjectionHeuristicDetector(map[string]any) (detectorImpl, error) {
	pack, err := loadInjectionPack()
	if err != nil {
		return nil, err
	}
	return &injectionHeuristicDetector{pack: pack}, nil
}

// seamWindow makes the pipeline read each part alone and the boundaries of
// adjacent parts in seam views (units.go).
func (*injectionHeuristicDetector) seamWindow() int { return heuristicSeamWindow }

func (d *injectionHeuristicDetector) detect(ctx context.Context, _ Env, _ string, content string) ([]Finding, error) {
	var found []bound
	budget := maxDecodeCandidates
	for _, w := range scanWindows(content) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%w: timeout", errAdapter)
		}
		text := content[w.start:w.end]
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
// and the last half of maxHeuristicScanBytes, cut at character boundaries.
func scanWindows(content string) []bound {
	if len(content) <= maxHeuristicScanBytes {
		return []bound{{0, len(content)}}
	}
	half := maxHeuristicScanBytes / 2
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
			for _, loc := range r.find(n.text) {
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

// normalizeForMatch normalises text; folded adds the look-alike and
// leetspeak folding.
func normalizeForMatch(text string, folded bool) normalized {
	runes := make([]nrune, 0, len(text))
	var buf [utf8.UTFMax]byte
	for i, r := range text {
		size := utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size = utf8.DecodeRuneInString(text[i:])
		}
		end := i + size
		if invisible(r) {
			continue
		}
		emit := func(c rune) {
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
		if r < utf8.RuneSelf {
			emit(r)
			continue
		}
		n := utf8.EncodeRune(buf[:], r)
		if norm.NFKC.IsNormal(buf[:n]) {
			emit(r)
			continue
		}
		for _, c := range norm.NFKC.String(string(r)) {
			if !invisible(c) {
				emit(c)
			}
		}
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

// decoded returns the ranges of text whose decoded content matches a rule,
// at this depth or, inside the decoded content, below it.
func (d *injectionHeuristicDetector) decoded(ctx context.Context, text string, depth int, budget *int) []bound {
	if depth > maxDecodeDepth || *budget <= 0 {
		return nil
	}
	var out []bound
	for _, cand := range decodeCandidates(text) {
		if *budget <= 0 || ctx.Err() != nil {
			break
		}
		*budget--
		plain, ok := decodeCandidate(text[cand.start:cand.end])
		if !ok {
			continue
		}
		if len(d.match(plain)) > 0 || len(d.decoded(ctx, plain, depth+1, budget)) > 0 {
			out = append(out, bound{start: cand.start, end: cand.end})
		}
	}
	return out
}

// decodeCandidates is every encoded-looking span of text, in order.
func decodeCandidates(text string) []bound {
	var out []bound
	for _, re := range []*regexp.Regexp{percentCandidate, hexCandidate, base64Candidate} {
		for _, loc := range re.FindAllStringIndex(text, maxDecodeCandidates) {
			out = append(out, bound{loc[0], loc[1]})
		}
	}
	slices.SortFunc(out, func(a, b bound) int { return a.start - b.start })
	return out
}

// decodeCandidate decodes one candidate as percent-encoding, hex or base64
// and returns the text when it is readable.
func decodeCandidate(s string) (string, bool) {
	if len(s) > maxDecodeCandidateBytes {
		s = s[:maxDecodeCandidateBytes]
	}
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
