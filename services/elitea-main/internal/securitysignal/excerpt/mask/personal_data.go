package mask

// The personal data rules: a port of the LLM gateway's built-in personal data
// pack (services/elitea-llm-gateway/internal/guardrail/personal_data.go). The
// gateway is a separate Go module, so the pack cannot be imported; this copy
// keeps its candidate patterns, its verifiers and its issuer and country
// tables. The masker and the gateway must agree on what a finding is (a value
// the gateway would not report is not masked here), so the two are pinned by
// one case file that both suites read:
// services/elitea-llm-gateway/internal/guardrail/testdata/personal_data_cases.json.
// Change the gateway pack and this port together, with a case for the change.

import (
	"regexp"
	"strings"
)

// Personal data rule ids, the labels of the gateway pack.
const (
	ruleEmail = "email"
	rulePhone = "phone"
	ruleCard  = "payment-card"
	ruleIBAN  = "iban"
)

// personalRule finds candidates and verifies each. verify returns the span of
// the finding inside the candidate's bounds, or ok=false to drop it.
type personalRule struct {
	id     string
	res    []*regexp.Regexp
	verify func(content string, start, end int) (int, int, bool)
}

// personalRules is the pack in the gateway's order.
var personalRules = []personalRule{
	{
		id:     ruleEmail,
		res:    []*regexp.Regexp{regexp.MustCompile(`[A-Za-z0-9._%+-]{1,64}@(?:[A-Za-z0-9-]{1,63}\.)+[A-Za-z]{2,24}`)},
		verify: verifyEmail,
	},
	{
		id: rulePhone,
		res: []*regexp.Regexp{
			regexp.MustCompile(`\+[0-9][0-9 ().-]{6,20}[0-9]`),
			regexp.MustCompile(`\(?[2-9][0-9]{2}\)?[ .-][0-9]{3}[ .-][0-9]{4}`),
		},
		verify: verifyPhone,
	},
	{
		id:     ruleCard,
		res:    []*regexp.Regexp{regexp.MustCompile(`[0-9](?:[ -]?[0-9]){12,18}`)},
		verify: verifyCard,
	},
	{
		id:     ruleIBAN,
		res:    []*regexp.Regexp{regexp.MustCompile(`[A-Z]{2}[0-9]{2}(?: ?[A-Z0-9]{1,4}){2,9}`)},
		verify: verifyIBAN,
	},
}

// personalFindings appends the personal data findings of content to out, the
// way the gateway detector finds them: per rule, a candidate that overlaps an
// earlier finding of the same rule is dropped, and after a candidate verifies
// the scan resumes at the end of the finding, not of the candidate (a
// greedy candidate can hold a second value: two IBANs separated by one
// space). The re-read is at most one candidate long per finding.
func personalFindings(content string, out []span) []span {
	for _, r := range personalRules {
		first := len(out)
		for _, re := range r.res {
			for pos := 0; pos < len(content); {
				m := re.FindStringIndex(content[pos:])
				if m == nil {
					break
				}
				mStart, mEnd := pos+m[0], pos+m[1]
				pos = mEnd
				start, end, ok := r.verify(content, mStart, mEnd)
				if !ok {
					continue
				}
				if end < mEnd {
					pos = end
				}
				if !overlapsAny(out[first:], start, end) {
					out = append(out, span{start: start, end: end, rule: r.id})
				}
			}
		}
	}
	return out
}

func overlapsAny(found []span, start, end int) bool {
	for _, f := range found {
		if start < f.end && f.start < end {
			return true
		}
	}
	return false
}

func isDigit(b byte) bool  { return b >= '0' && b <= '9' }
func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

func digitsOf(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// e-mail

// assetExtensions are the image endings of a retina asset name such as
// `icon@2x.png`.
var assetExtensions = map[string]bool{
	"png": true, "jpg": true, "jpeg": true, "gif": true, "svg": true, "webp": true,
	"avif": true, "heic": true, "bmp": true, "ico": true,
}

// assetLike reports whether the domain is `<n>x.<image extension>`.
func assetLike(domain string) bool {
	dot := strings.IndexByte(domain, '.')
	if dot < 2 || strings.Count(domain, ".") != 1 || domain[dot-1] != 'x' {
		return false
	}
	for i := 0; i < dot-1; i++ {
		if !isDigit(domain[i]) {
			return false
		}
	}
	return assetExtensions[domain[dot+1:]]
}

// reservedMailDomains are documentation domains (RFC 2606, RFC 6761).
var reservedMailDomains = map[string]bool{
	"example.com": true, "example.org": true, "example.net": true, "example.edu": true,
	"localhost": true, "invalid": true,
}

func verifyEmail(content string, start, end int) (int, int, bool) {
	addr := content[start:end]
	at := strings.LastIndexByte(addr, '@')
	local, domain := addr[:at], strings.ToLower(addr[at+1:])
	skip := 0
	if i := strings.LastIndex(local, ".."); i >= 0 {
		skip = i + 2
	}
	for skip < len(local) && local[skip] == '.' {
		skip++
	}
	local = local[skip:]
	if local == "" || strings.HasSuffix(local, ".") {
		return 0, 0, false
	}
	dot := strings.LastIndexByte(domain, '.')
	if dot < 0 || assetLike(domain) || reservedMailDomains[domain] {
		return 0, 0, false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return 0, 0, false
		}
	}
	return start + skip, end, true
}

// ---------------------------------------------------------------------------
// phone

func verifyPhone(content string, start, end int) (int, int, bool) {
	if start > 0 && (isDigit(content[start-1]) || isLetter(content[start-1])) {
		return 0, 0, false
	}
	if end < len(content) && isDigit(content[end]) {
		return 0, 0, false
	}
	text := content[start:end]
	digits := digitsOf(text)
	if text[0] == '+' {
		if len(digits) < 8 || len(digits) > 15 {
			return 0, 0, false
		}
		if digits[0] == '0' {
			return 0, 0, false
		}
		if len(digits) < 10 && !strings.ContainsAny(text, " ().-") {
			return 0, 0, false
		}
		return start, end, true
	}
	if len(digits) != 10 || digits[3] < '2' {
		return 0, 0, false
	}
	return start, end, true
}

// ---------------------------------------------------------------------------
// payment card

// cardIssuer reports whether the number has a known issuer prefix and a
// length that issuer uses.
func cardIssuer(d string) bool {
	n := len(d)
	p2, p3, p4 := d[:2], d[:3], d[:4]
	switch {
	case d[0] == '4': // Visa
		return n == 13 || n == 16 || n == 19
	case p2 == "34" || p2 == "37": // American Express
		return n == 15
	case p2 >= "51" && p2 <= "55", p4 >= "2221" && p4 <= "2720": // Mastercard
		return n == 16
	case p4 == "6011", p2 == "65", p3 >= "644" && p3 <= "649": // Discover
		return n >= 16 && n <= 19
	case p4 >= "3528" && p4 <= "3589": // JCB
		return n >= 16 && n <= 19
	case p3 >= "300" && p3 <= "305", p2 == "36", p2 == "38", p2 == "39": // Diners Club
		return n >= 14 && n <= 19
	case p2 == "62": // UnionPay
		return n >= 16 && n <= 19
	case p2 == "50", p2 >= "56" && p2 <= "58", p2 == "67": // Maestro
		return n >= 12 && n <= 19
	}
	return false
}

func luhnValid(d string) bool {
	sum, double := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		v := int(d[i] - '0')
		if double {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
		double = !double
	}
	return sum%10 == 0
}

func cardSeparators(text string) bool {
	var sep byte
	for i := 0; i < len(text); i++ {
		if isDigit(text[i]) {
			continue
		}
		if sep == 0 {
			sep = text[i]
		}
		if text[i] != sep {
			return false
		}
	}
	return true
}

func allSameDigit(d string) bool {
	for i := 1; i < len(d); i++ {
		if d[i] != d[0] {
			return false
		}
	}
	return true
}

func verifyCard(content string, start, end int) (int, int, bool) {
	if start > 0 {
		b := content[start-1]
		if isDigit(b) || isLetter(b) || b == '_' || b == '-' && start > 1 && isDigit(content[start-2]) {
			return 0, 0, false
		}
	}
	text := content[start:end]
	for from := 0; from < len(text); from++ {
		if !isDigit(text[from]) || (from > 0 && text[from-1] != ' ') {
			continue
		}
		if s, e, ok := cardPrefix(text[from:]); ok {
			return start + from + s, start + from + e, true
		}
	}
	return 0, 0, false
}

func cardPrefix(text string) (int, int, bool) {
	for stop := len(text); stop >= 13; stop-- {
		if !isDigit(text[stop-1]) {
			continue
		}
		part := text[:stop]
		d := digitsOf(part)
		if len(d) < 13 || len(d) > 19 {
			continue
		}
		if stop < len(text) && isDigit(text[stop]) {
			continue
		}
		if !cardSeparators(part) || allSameDigit(d) || !cardIssuer(d) || !luhnValid(d) {
			continue
		}
		return 0, stop, true
	}
	return 0, 0, false
}

// ---------------------------------------------------------------------------
// IBAN

// ibanLengths is the registered IBAN length per country (SWIFT IBAN
// registry), the gateway's table; the shared case file pins it.
var ibanLengths = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29,
	"BY": 28, "CH": 21, "CR": 22, "CY": 28, "CZ": 24, "DE": 22, "DK": 18, "DO": 28, "EE": 20, "EG": 29,
	"ES": 24, "FI": 18, "FO": 18, "FR": 27, "GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28,
	"HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27, "JO": 30, "KW": 30, "KZ": 20,
	"LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "LY": 25, "MC": 27, "MD": 24, "ME": 22,
	"MK": 19, "MR": 27, "MT": 31, "MU": 30, "NL": 18, "NO": 15, "PK": 24, "PL": 28, "PS": 29, "PT": 25,
	"QA": 29, "RO": 24, "RS": 22, "SA": 24, "SC": 31, "SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27,
	"ST": 25, "SV": 28, "TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20,
}

func ibanMod97(iban string) bool {
	rem := 0
	rearranged := iban[4:] + iban[:4]
	for i := 0; i < len(rearranged); i++ {
		c := rearranged[i]
		switch {
		case isDigit(c):
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rem == 1
}

func verifyIBAN(content string, start, end int) (int, int, bool) {
	if start > 0 {
		b := content[start-1]
		if isDigit(b) || isLetter(b) || b == '_' {
			return 0, 0, false
		}
	}
	text := content[start:end]
	length, ok := ibanLengths[text[:2]]
	if !ok {
		return 0, 0, false
	}
	count, stop := 0, -1
	for i := 0; i < len(text); i++ {
		if text[i] == ' ' {
			continue
		}
		count++
		if count == length {
			stop = i + 1
			break
		}
	}
	if stop < 0 {
		return 0, 0, false
	}
	if stop < len(text) && text[stop] != ' ' {
		return 0, 0, false
	}
	if end == start+stop && end < len(content) && (isDigit(content[end]) || isLetter(content[end])) {
		return 0, 0, false
	}
	compact := strings.ReplaceAll(text[:stop], " ", "")
	if !ibanMod97(compact) {
		return 0, 0, false
	}
	return start, start + stop, true
}
