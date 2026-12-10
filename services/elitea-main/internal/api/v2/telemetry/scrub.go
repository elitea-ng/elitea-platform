package telemetry

import (
	"regexp"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// The server scrubber (ADR-0058 §12, E9.1b): the second net. Every free-text
// field of a report goes through it whatever the client did. It has two
// layers:
//
//  1. The text rules of the client scrubber (libs/ts/client-core
//     src/telemetry/scrubText.ts, E9.2), ported rule for rule with the same
//     markers, so a report the client scrubbed comes through unchanged and
//     a drift between the two shows in one case file
//     (libs/ts/client-core/test/scrub-cases.json, read by scrub_test.go and
//     by the client's own suite). The whitespace classes are wider than the
//     client's: a Unicode space does not hide a home path or a credential.
//  2. The platform secret rule set (libs/rust/local-tools/src/handoff
//     secret_rules.json, through internal/securitysignal/excerpt/mask, the
//     rules the gateway's secrets detector and the signal excerpt masker
//     use): a field that still holds a finding after the text rules is
//     dropped and counted, never sent on. The scrubber adds no rule of its
//     own to that set.
//
// The markers a rule writes never repeat any part of the value, and running
// the rules twice gives the same text.

// The markers, as the client writes them.
const (
	markerRedacted = "[redacted]"
	markerJWT      = "[jwt]"
	markerToken    = "[token]"
	markerHome     = "~"
)

// wsClass is the body of a whitespace character class: ASCII whitespace and
// the Unicode spaces (JavaScript's \s, which the client rules use, holds the
// same set; Go's \s is ASCII only).
const wsClass = `\s\x{0B}\x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// rule compiles a client rule written with {WS} (inside a class) and {S}
// (a whitespace character) placeholders.
func rule(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.NewReplacer("{WS}", wsClass, "{S}", "["+wsClass+"]").Replace(pattern))
}

var (
	windowsHome   = rule(`(?i)\b[A-Za-z]:[\\/]+Users[\\/]+[^\\/{WS}:'"()<>]+`)
	macHome       = rule(`(^|[{WS}('"@=:]|file://)/Users/[^/{WS}:'"()<>]+`)
	linuxHome     = rule(`(^|[{WS}('"@=:]|file://)/home/[^/{WS}:'"()<>]+`)
	urlUserinfo   = rule(`(?i)\b([a-z][a-z0-9+.-]*://)[^{WS}/?#@"'<>()]+@`)
	authorization = rule(`(?i)\b(proxy-authorization|authorization)({S}*[=:]{S}*)(?:(?:bearer|basic|token|digest){S}+)?[^{WS},;"'<>()]+`)
	bearer        = rule(`(?i)\bbearer{S}+[A-Za-z0-9._~+/-]+=*`)
	// A personal access token in the v2 format (issue 2960), its prefix and
	// id included: the whole token goes, not only its long tail.
	pat           = regexp.MustCompile(`\belitea_pat_[0-9]+_[A-Za-z0-9_-]+`)
	jwt           = rule(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)
	urlQuery      = rule(`(?i)\b([a-z][a-z0-9+.-]*://[^{WS}?#"'<>()]*)([?#][^{WS}"'<>()]*)`)
	framePosition = regexp.MustCompile(`(?::\d+){1,2}$`)
	credential    = rule(`(?i)\b(access_token|refresh_token|id_token|client_secret|api[_-]?key|apikey|password|passwd|secret|token|session_?id|cookie|set-cookie|signature|x-api-key)\b({S}*[=:]{S}*)("[^"]*"|'[^']*'|[^{WS}&,;"'<>()]+)`)
	opaque        = regexp.MustCompile(`[A-Za-z0-9_+=-]{32,}`)
	hasLetter     = regexp.MustCompile(`[A-Za-z]`)
	hasDigit      = regexp.MustCompile(`[0-9]`)
)

// replaceGroups replaces every match of re in text with what replace answers
// for its groups (groups[0] is the whole match; an absent group is "").
func replaceGroups(re *regexp.Regexp, text string, replace func(groups []string) string) string {
	matches := re.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, m := range matches {
		groups := make([]string, len(m)/2)
		for i := range groups {
			if m[2*i] >= 0 {
				groups[i] = text[m[2*i]:m[2*i+1]]
			}
		}
		b.WriteString(text[last:m[0]])
		b.WriteString(replace(groups))
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// scrubText is one free-text field with every text rule applied, in the
// client's order.
func scrubText(text string) string {
	text = windowsHome.ReplaceAllLiteralString(text, markerHome)
	text = replaceGroups(macHome, text, func(g []string) string { return g[1] + markerHome })
	text = replaceGroups(linuxHome, text, func(g []string) string { return g[1] + markerHome })
	return scrubCredentials(text)
}

// scrubCredentials is every text rule but the home directory's.
func scrubCredentials(text string) string {
	text = pat.ReplaceAllLiteralString(text, markerToken)
	text = replaceGroups(urlUserinfo, text, func(g []string) string { return g[1] + markerRedacted + "@" })
	text = replaceGroups(authorization, text, func(g []string) string { return g[1] + g[2] + markerRedacted })
	text = bearer.ReplaceAllLiteralString(text, "Bearer "+markerRedacted)
	text = jwt.ReplaceAllLiteralString(text, markerJWT)
	text = replaceGroups(urlQuery, text, func(g []string) string { return g[1] + framePosition.FindString(g[2]) })
	text = replaceGroups(credential, text, func(g []string) string { return g[1] + g[2] + markerRedacted })
	return opaque.ReplaceAllStringFunc(text, func(run string) string {
		if hasLetter.MatchString(run) && hasDigit.MatchString(run) {
			return markerToken
		}
		return run
	})
}

// markerStrip turns each marker into its bare word before the secret rules
// read a scrubbed field: `password=[redacted]` is a scrubbed credential, not
// one in the clear. The platform rule for a password assignment allows the
// word "redacted" as a value, and a marker removed outright would make the
// text after it read as the value.
var markerStrip = strings.NewReplacer(markerRedacted, "redacted", markerJWT, "jwt", markerToken, "token")

// holdsSecret reports whether a scrubbed field still holds a finding of the
// platform secret rule set (fail closed: see mask.ContainsSecret).
func holdsSecret(scrubbed string) bool {
	return mask.ContainsSecret(markerStrip.Replace(scrubbed))
}
