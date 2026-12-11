// Package publishcontent holds the content rules that every publish validator
// shares: the placeholder-text and secret-shaped-value patterns the legacy
// runtime applies to agents, sub-agents and skills
// (legacy publish_utils.py PLACEHOLDER_RE and SECRET_RE).
//
// Both the skill publish validator (api/v2/skillpublish) and the agent publish
// validator (api/v2/eliteacore) read them from here, so the two cannot drift.
package publishcontent

import "regexp"

var (
	// placeholderPattern is the legacy PLACEHOLDER_RE with word boundaries
	// around its words, so a word that merely contains one ("Todoist",
	// "mastodon") does not match. Whole words still do, as in legacy.
	placeholderPattern = regexp.MustCompile(`(?i)\b(?:TODO|TBD|Lorem|FIXME|placeholder|insert here)\b|\[REPLACE\]`)

	// secretPattern is the legacy SECRET_RE with two changes (issue 3534):
	//   - an `sk-` key may carry `_` and `-` after the prefix, as provider keys
	//     such as `sk-proj-...` do, and the prefix must start a word so prose
	//     like "task-based-..." does not match;
	//   - `password=`, `api_key:` and `secret_key:` match only when a value
	//     follows, so text that names the setting without a value, or shows a
	//     `<your key>` or `${VAR}` stand-in, is not reported as a secret.
	secretPattern = regexp.MustCompile(`(?i)\bsk-[a-zA-Z0-9_-]{20,}` +
		`|Bearer\s+[a-zA-Z0-9]{10,}` +
		`|(?:password|api[_\-]?key|secret[_\-]?key)\s*[:=]\s*["']?[^\s"'<{$]{6,}`)
)

// HasPlaceholder reports whether text contains draft or placeholder text.
func HasPlaceholder(text string) bool { return placeholderPattern.MatchString(text) }

// HasSecret reports whether text contains a value shaped like a secret or an
// API key. It reports only that one is there: callers must never echo the
// match back, so no finding can leak the value it warns about.
func HasSecret(text string) bool { return secretPattern.MatchString(text) }
