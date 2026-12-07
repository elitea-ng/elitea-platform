package platformconfig

// The security notice on the sign-in pages (ADR-0058 section 7, story E0.13,
// issue 2340): the `disclosure_text` key of the `security_signals` section.
//
// The rest of that section lives in internal/securitysignal/signalconfig,
// which internal gRPC listeners must not reach. The sign-in pages are
// served by internal/api/browserauth, which only needs this one key, so the
// key, its default, its rule and its reader live here; signalconfig names
// the same key and calls the same rule when the section is saved.
//
// The text is configuration the organisation's legal function owns. The
// product ships a short, neutral default; an administrator may change it or
// empty it. Empty shows nothing. A stored value that the save path would
// refuse (only a hand-written row can hold one) reads as the default, so a
// broken row never silently removes the notice.

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionSecuritySignals is the security signal configuration section
// (signalconfig.SectionSecuritySignals is the same id).
const SectionSecuritySignals = "security_signals"

// KeySecuritySignalsDisclosureText is the sentence the sign-in pages show.
const KeySecuritySignalsDisclosureText = "disclosure_text"

// MaxSecurityDisclosureTextRunes bounds the sentence.
const MaxSecurityDisclosureTextRunes = 500

// DefaultSecurityDisclosureText is the sentence before any save.
const DefaultSecurityDisclosureText = "Security events on this system are recorded and may be reported to your organisation's security team."

// ValidateSecurityDisclosureText checks a saved value: plain text of at most
// MaxSecurityDisclosureTextRunes characters, no markup (no angle bracket)
// and no control character (so no line break). An empty string is
// valid: it shows nothing. It returns the reason the operator is shown, or
// "".
func ValidateSecurityDisclosureText(raw any) string {
	text, ok := raw.(string)
	if !ok {
		return "must be text"
	}
	if !utf8.ValidString(text) {
		return "must be valid UTF-8 text"
	}
	trimmed := strings.TrimSpace(text)
	if text != "" && trimmed == "" {
		// The page would show nothing while the save looks like a notice:
		// hiding it is an explicit empty value.
		return "is only white space; save an empty value to show no notice"
	}
	if n := utf8.RuneCountInString(trimmed); n > MaxSecurityDisclosureTextRunes {
		return fmt.Sprintf("has %d characters; at most %d", n, MaxSecurityDisclosureTextRunes)
	}
	if strings.ContainsAny(text, "<>") {
		return "must be plain text: no markup (< or >)"
	}
	for _, r := range text {
		// Control characters, the line and paragraph separators, and the
		// invisible format characters (bidirectional overrides, zero-width
		// characters) would break the one paragraph or reorder what it says.
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return "must be one paragraph of plain text: no line break, control or invisible formatting character"
		}
	}
	return ""
}

// SecurityDisclosureTextFromValues reads the sentence from the stored
// section: the default when the key was never saved or holds a value the
// save path would refuse, "" when an administrator emptied it, else the
// saved text.
func SecurityDisclosureTextFromValues(v Values) string {
	raw, present := v[KeySecuritySignalsDisclosureText]
	if !present {
		return DefaultSecurityDisclosureText
	}
	if ValidateSecurityDisclosureText(raw) != "" {
		return DefaultSecurityDisclosureText
	}
	return strings.TrimSpace(raw.(string))
}

// SecurityDisclosureReader reads the sentence from centry.platform_config.
// It satisfies browserauth.DisclosureSource; the pages cache what it
// returns and show the default when it fails.
type SecurityDisclosureReader struct {
	query QueryFunc
}

// NewSecurityDisclosureReader reads through pool. A nil pool reads the
// default.
func NewSecurityDisclosureReader(pool *pgxpool.Pool) *SecurityDisclosureReader {
	if pool == nil {
		return &SecurityDisclosureReader{}
	}
	return &SecurityDisclosureReader{query: func(ctx context.Context, sql string, args ...any) (Rows, error) {
		return pool.Query(ctx, sql, args...)
	}}
}

// NewSecurityDisclosureReaderVia reads through query (tests).
func NewSecurityDisclosureReaderVia(query QueryFunc) *SecurityDisclosureReader {
	return &SecurityDisclosureReader{query: query}
}

// DisclosureText returns the sentence the sign-in pages show.
func (r *SecurityDisclosureReader) DisclosureText(ctx context.Context) (string, error) {
	if r == nil || r.query == nil {
		return DefaultSecurityDisclosureText, nil
	}
	values, err := LoadVia(ctx, r.query, SectionSecuritySignals)
	if err != nil {
		return "", err
	}
	return SecurityDisclosureTextFromValues(values), nil
}
