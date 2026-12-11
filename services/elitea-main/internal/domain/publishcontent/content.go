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
	// placeholderPattern is the legacy PLACEHOLDER_RE, unchanged.
	placeholderPattern = regexp.MustCompile(`(?i)TODO|TBD|Lorem|FIXME|\[REPLACE\]|placeholder|insert here`)

	// secretPattern is the legacy SECRET_RE with one change to its first
	// alternative: an `sk-` key may carry `_` and `-` after the prefix
	// (provider keys such as `sk-proj-...` do), and the prefix must start a
	// word so prose like "task-based-..." does not match (issue 3534).
	secretPattern = regexp.MustCompile(`(?i)\bsk-[a-zA-Z0-9_-]{20,}|password\s*=|Bearer\s+[a-zA-Z0-9]{10,}|api[_\-]?key\s*[:=]|secret[_\-]?key\s*[:=]`)
)

// HasPlaceholder reports whether text contains draft or placeholder text.
func HasPlaceholder(text string) bool { return placeholderPattern.MatchString(text) }

// HasSecret reports whether text contains a value shaped like a secret or an
// API key. It reports only that one is there: callers must never echo the
// match back, so no finding can leak the value it warns about.
func HasSecret(text string) bool { return secretPattern.MatchString(text) }
