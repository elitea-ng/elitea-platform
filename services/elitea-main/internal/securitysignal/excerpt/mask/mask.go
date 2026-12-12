// Package mask masks secrets and personal data in the text of a signal
// excerpt before it leaves the platform (ADR-0058 section 7, E7.2b #2683).
//
// An excerpt is cut from stored step content, so it can hold exactly what the
// guardrails look for. Mask replaces every finding of the platform secret
// rules and of the four personal data rules with a fixed token that carries
// none of the value:
//
//	[secret]  a credential of the platform secret rule set
//	[email]   an e-mail address
//	[phone]   a phone number
//	[card]    a payment card number (issuer and Luhn checked)
//	[iban]    an IBAN (country, length and mod-97 checked)
//
// The rules are the gateway's (the secrets detector and the personal data
// pack of services/elitea-llm-gateway/internal/guardrail), so the masker and
// the gateway agree on what a finding is: secret_rules.json is a byte copy of
// libs/rust/local-tools/src/handoff/secret_rules.json (pin_test.go), and the
// personal data port is pinned by a case file both suites read.
//
// Properties:
//
//   - The output never holds a substring a rule reports: Mask repeats its
//     pass until a pass finds nothing (a token alone is never a finding), so
//     Mask(Mask(x)) == Mask(x) and the second call reports nothing found.
//   - Mask first, cut after. A value that starts inside an excerpt window
//     and ends outside it must not leave its first half in the clear, so the
//     caller passes the window with a margin (Margin, or the whole part) and
//     cuts after masking; MaskWindow does both and keeps a token whole.
//   - Look-alike characters: a value in full-width forms or split by
//     zero-width characters is read through the fold of lookalike.go and
//     masked whole, with the gateway's fold.
//   - Bounded work: an input over MaxInputBytes, an input that is not valid
//     UTF-8, a rule set that does not load, or a text that still has a
//     finding after maxPasses passes is not masked piecemeal: the whole text
//     becomes one [secret] token (fail closed). Every rule is RE2.
//   - The package never logs, and an error never quotes the text.
package mask

import (
	_ "embed"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// The tokens a masked value is replaced with.
const (
	TokenSecret = "[secret]"
	TokenEmail  = "[email]"
	TokenPhone  = "[phone]"
	TokenCard   = "[card]"
	TokenIBAN   = "[iban]"
)

// MaxInputBytes bounds the text Mask reads: an excerpt window with its
// margins is a few kilobytes. A longer text is masked whole (fail closed).
const MaxInputBytes = 64 << 10

// Margin is the margin, in bytes, a caller adds on each side of an excerpt
// window before masking when the stored part is over MaxInputBytes; a part
// that fits is passed whole. It covers every rule whose match has a bounded
// length. A rule with an open-ended match (a private key block, a long
// token) is only recognised when the value's start is inside the padded
// text: from inside the window alone, the body of a long key block is not a
// finding. The excerpt builder (E7.2c) therefore never pads: it makes an
// excerpt only of a part of at most MaxInputBytes, masked whole.
const Margin = 1024

// maxPasses bounds the passes of one Mask call. A pass that finds nothing
// ends it; real text needs one or two.
const maxPasses = 4

//go:embed secret_rules.json
var secretRulesJSON []byte

// ruleSecret is the rule id of every secret finding: the token does not say
// which credential it was.
const ruleSecret = "secret"

type secretRule struct {
	re          *regexp.Regexp
	secretGroup int
	allow       []*regexp.Regexp
}

var (
	secretRulesOnce sync.Once
	secretRules     []secretRule
	secretRulesErr  error
)

// errRules says that the embedded rule set does not load; it never names a
// rule's text.
var errRules = errors.New("mask: the embedded secret rule set does not load")

// loadSecretRules compiles the embedded rule set once, the way the gateway's
// secrets detector does.
func loadSecretRules() ([]secretRule, error) {
	secretRulesOnce.Do(func() {
		var doc struct {
			Rules []struct {
				Regex       string   `json:"regex"`
				SecretGroup int      `json:"secret_group"`
				Allow       []string `json:"allow"`
			} `json:"rules"`
		}
		if err := json.Unmarshal(secretRulesJSON, &doc); err != nil || len(doc.Rules) == 0 {
			secretRulesErr = errRules
			return
		}
		for _, r := range doc.Rules {
			re, err := regexp.Compile(r.Regex)
			if err != nil || r.SecretGroup < 0 || r.SecretGroup > re.NumSubexp() {
				secretRules, secretRulesErr = nil, errRules
				return
			}
			rule := secretRule{re: re, secretGroup: r.SecretGroup}
			for _, a := range r.Allow {
				are, err := regexp.Compile(a)
				if err != nil {
					secretRules, secretRulesErr = nil, errRules
					return
				}
				rule.allow = append(rule.allow, are)
			}
			secretRules = append(secretRules, rule)
		}
	})
	return secretRules, secretRulesErr
}

// span is one finding: a byte range and the rule that found it.
type span struct {
	start, end int
	rule       string
}

// replacement is one masked range of a pass: [start, end) of the pass's
// input became token.
type replacement struct {
	start, end int
	token      string
}

// tokenOf is the token of a rule; the rank orders tokens when findings of
// two rules overlap (a secret wins, then a checksum-verified number).
func tokenOf(rule string) (string, int) {
	switch rule {
	case ruleSecret:
		return TokenSecret, 5
	case ruleCard:
		return TokenCard, 4
	case ruleIBAN:
		return TokenIBAN, 3
	case rulePhone:
		return TokenPhone, 2
	case ruleEmail:
		return TokenEmail, 1
	}
	return TokenSecret, 5
}

var allTokens = []string{TokenSecret, TokenEmail, TokenPhone, TokenCard, TokenIBAN}

// Mask returns text with every secret and personal data finding replaced by
// its token, and whether it replaced anything. The result never holds part
// of a value; see the package documentation for the fail-closed cases.
func Mask(text string) (string, bool) {
	r := run(text)
	return r.out, r.found
}

// MaskWindow masks padded (the excerpt window [lo, hi) with its margins,
// byte offsets on rune boundaries) and returns the masked text of the window
// only, and whether anything in padded was masked. A value that straddles
// an edge of the window is masked as a whole and its token is kept whole in
// the result: masking runs before the cut. Bounds that are out of range or
// not on a rune boundary return an error that never quotes the text.
func MaskWindow(padded string, lo, hi int) (string, bool, error) {
	if lo < 0 || hi < lo || hi > len(padded) {
		return "", false, errors.New("mask: window out of range")
	}
	if !utf8.ValidString(padded) {
		return TokenSecret, true, nil
	}
	if !runeStart(padded, lo) || !runeStart(padded, hi) {
		return "", false, errors.New("mask: window not on a rune boundary")
	}
	r := run(padded)
	if r.closed {
		return TokenSecret, true, nil
	}
	from, to := lo, hi
	for _, pass := range r.passes {
		from = mapPos(from, pass, false)
		to = mapPos(to, pass, true)
	}
	return r.out[from:to], r.found, nil
}

func runeStart(s string, i int) bool {
	return i == len(s) || utf8.RuneStart(s[i])
}

// mapPos maps a position in a pass's input to its output. A position inside
// a replaced range moves to the start of its token (a window start) or past
// its end (a window end), so the token is kept whole.
func mapPos(p int, pass []replacement, end bool) int {
	shift := 0
	for _, r := range pass {
		switch {
		case p >= r.end:
			shift += len(r.token) - (r.end - r.start)
		case p > r.start:
			if end {
				return r.start + shift + len(r.token)
			}
			return r.start + shift
		default:
			return p + shift
		}
	}
	return p + shift
}

// result is what one Mask call did; the counts are for the bound tests.
type result struct {
	out     string
	found   bool
	closed  bool
	passes  [][]replacement
	scanned int
}

func run(text string) result {
	if len(text) > MaxInputBytes || !utf8.ValidString(text) {
		return result{out: TokenSecret, found: true, closed: true}
	}
	rules, err := loadSecretRules()
	if err != nil {
		return result{out: TokenSecret, found: true, closed: true}
	}
	res := result{out: text}
	for range maxPasses {
		reps, scanned := findingsOf(rules, res.out)
		res.scanned += scanned
		if len(reps) == 0 {
			return res
		}
		res.found = true
		res.passes = append(res.passes, reps)
		res.out = apply(res.out, reps)
		if len(res.out) > 8*MaxInputBytes {
			break
		}
	}
	// A finding is left after maxPasses passes: never return a partly
	// masked text.
	return result{out: TokenSecret, found: true, closed: true, scanned: res.scanned}
}

// findings returns the merged, ordered replacements of one pass: every
// finding widened to the whole tokens it touches, overlapping findings
// merged, and a range that holds only tokens dropped (it is masked already).
func findings(rules []secretRule, text string) []replacement {
	reps, _ := findingsOf(rules, text)
	return reps
}

// findingsOf is findings, and the bytes it read: the text, and the folded
// copy when the look-alike fold (lookalike.go) changes the text.
func findingsOf(rules []secretRule, text string) ([]replacement, int) {
	found := rawFindings(rules, text, nil)
	scanned := len(text)
	if ft, ok := foldLookalikes(text); ok {
		scanned += len(ft.text)
		for _, f := range rawFindings(rules, ft.text, nil) {
			if f.end <= f.start || f.start < 0 || f.end > len(ft.text) {
				continue
			}
			atEnd := f.end == len(ft.text)
			f.start, f.end = ft.original(f.start, f.end)
			if atEnd {
				f.end = len(text)
			}
			// Unlike the gateway, which reports the finding read as written
			// when a folded one of the same rule overlaps it, the masker
			// keeps both and merge joins them: the mask covers the union, so
			// it never masks less than the gateway reports and never leaves
			// the tail of a value split by an invisible character in the
			// clear ("+44 20 7946<U+200B>0958" is masked whole).
			found = append(found, f)
		}
	}
	return merge(text, found), scanned
}

// rawFindings appends the secret and personal data findings of text to out;
// every span is non-empty.
func rawFindings(rules []secretRule, text string, out []span) []span {
	for _, r := range rules {
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[2*r.secretGroup], m[2*r.secretGroup+1]
			if start < 0 || end <= start || allowed(r.allow, text[start:end]) {
				continue
			}
			out = append(out, span{start: start, end: end, rule: ruleSecret})
		}
	}
	return personalFindings(text, out)
}

// merge widens every finding to the whole tokens it touches, merges
// overlapping findings and drops a range that holds only tokens.
func merge(text string, found []span) []replacement {
	if len(found) == 0 {
		return nil
	}
	tokens := tokenRanges(text)
	for i := range found {
		found[i].start, found[i].end = widen(tokens, found[i].start, found[i].end)
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].start != found[j].start {
			return found[i].start < found[j].start
		}
		return found[i].end > found[j].end
	})
	var out []replacement
	var cur replacement
	curRank := 0
	flush := func() {
		if cur.end > cur.start && !onlyTokens(tokens, cur.start, cur.end) {
			out = append(out, cur)
		}
	}
	for i, f := range found {
		token, rank := tokenOf(f.rule)
		if i > 0 && f.start < cur.end {
			if f.end > cur.end {
				cur.end = f.end
			}
			if rank > curRank {
				cur.token, curRank = token, rank
			}
			continue
		}
		if i > 0 {
			flush()
		}
		cur, curRank = replacement{start: f.start, end: f.end, token: token}, rank
	}
	flush()
	return out
}

func allowed(allow []*regexp.Regexp, secret string) bool {
	for _, a := range allow {
		if a.MatchString(secret) {
			return true
		}
	}
	return false
}

// tokenRanges returns the byte ranges of the tokens in text, in order and
// without overlap (no token is a prefix or a suffix of another).
func tokenRanges(text string) [][2]int {
	var out [][2]int
	for i := 0; i < len(text); {
		j := strings.IndexByte(text[i:], '[')
		if j < 0 {
			break
		}
		i += j
		matched := false
		for _, t := range allTokens {
			if strings.HasPrefix(text[i:], t) {
				out = append(out, [2]int{i, i + len(t)})
				i += len(t)
				matched = true
				break
			}
		}
		if !matched {
			i++
		}
	}
	return out
}

// widen extends [start, end) to the whole of every token it touches, so a
// later pass never cuts a token in two.
func widen(tokens [][2]int, start, end int) (int, int) {
	for _, t := range tokensIn(tokens, start, end) {
		if t[0] < start {
			start = t[0]
		}
		if t[1] > end {
			end = t[1]
		}
	}
	return start, end
}

// tokensIn returns the tokens that overlap [start, end): a binary search,
// so a text full of tokens costs no more than one with none.
func tokensIn(tokens [][2]int, start, end int) [][2]int {
	i := sort.Search(len(tokens), func(i int) bool { return tokens[i][1] > start })
	j := i
	for j < len(tokens) && tokens[j][0] < end {
		j++
	}
	return tokens[i:j]
}

// onlyTokens reports whether [start, end) is made of whole tokens only.
func onlyTokens(tokens [][2]int, start, end int) bool {
	covered := 0
	for _, t := range tokensIn(tokens, start, end) {
		if t[0] >= start && t[1] <= end {
			covered += t[1] - t[0]
		}
	}
	return covered == end-start
}

// apply writes text with each replacement's range replaced by its token.
func apply(text string, reps []replacement) string {
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, r := range reps {
		b.WriteString(text[last:r.start])
		b.WriteString(r.token)
		last = r.end
	}
	b.WriteString(text[last:])
	return b.String()
}

// ContainsSecret reports whether text holds a finding of the platform
// secret rules (the rule set Mask and the gateway's secrets detector use;
// the personal data rules are not applied). Signal ingest calls it on every
// string field it keeps (ADR-0058 section 7, issue 2339), so ingest and the
// content controls agree on what a credential looks like and a new rule
// lands in one place. It reads the look-alike fold too, as Mask does. It
// fails closed: a text over MaxInputBytes, a text that is not valid UTF-8
// or a rule set that does not load reports true.
func ContainsSecret(text string) bool {
	if len(text) > MaxInputBytes || !utf8.ValidString(text) {
		return true
	}
	rules, err := loadSecretRules()
	if err != nil {
		return true
	}
	if secretIn(rules, text) {
		return true
	}
	// A key in full-width forms or split by invisible characters is read
	// through the look-alike fold, as Mask and the gateway read it.
	ft, ok := foldLookalikes(text)
	return ok && secretIn(rules, ft.text)
}

// secretIn reports whether text holds a finding of rules.
func secretIn(rules []secretRule, text string) bool {
	for _, r := range rules {
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[2*r.secretGroup], m[2*r.secretGroup+1]
			if start >= 0 && end > start && !allowed(r.allow, text[start:end]) {
				return true
			}
		}
	}
	return false
}
