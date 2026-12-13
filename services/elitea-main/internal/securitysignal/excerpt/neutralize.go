// Package excerpt builds the excerpt of the `excerpt` content level
// (ADR-0058 section 7, story E7.2c, issue 2684): at most 256 characters of
// stored step content around the span a signal's locator names, masked for
// secrets and personal data. It is built at export time, per batch, and is
// never written to the ledger, the chained form, the windows table, a dead
// letter, a log line or a metric label.
//
// The locator's byte range is in the coordinates the LLM gateway scanned:
// the inner text of the untrusted envelope, which the worker writes from the
// stored step content through the envelope's neutraliser. The neutraliser
// can change the bytes (each `<untrusted` or `</untrusted` delimiter gains
// three bytes), so Build applies the same rule to the stored part before it
// slices. Neutralize is the Go port of the Rust neutraliser
// (libs/rust/untrusted-envelope, `neutralize`); the shared vector files of
// E1.16 and E7.5 pin the two to each other (neutralize_test.go).
package excerpt

import "strings"

// envelopeTag is the tag name of the untrusted envelope (ENVELOPE_TAG).
const envelopeTag = "untrusted"

// Neutralize writes the `<` of every envelope delimiter as `&lt;`: every
// `<untrusted` or `</untrusted`, in any case, with ASCII whitespace allowed
// after `<` and after `/`. It is the Rust neutraliser's rule, byte for byte.
func Neutralize(content string) string {
	if !strings.Contains(content, "<") {
		return content
	}
	var out strings.Builder
	copied := 0
	for i := 0; i < len(content); i++ {
		if content[i] != '<' || !opensDelimiter(content[i+1:]) {
			continue
		}
		if out.Len() == 0 {
			out.Grow(len(content) + 8)
		}
		out.WriteString(content[copied:i])
		out.WriteString("&lt;")
		copied = i + 1
	}
	if copied == 0 {
		return content
	}
	out.WriteString(content[copied:])
	return out.String()
}

// opensDelimiter reports whether the bytes after a `<` spell the tag:
// optional ASCII whitespace (space, tab, line feed, form feed, carriage
// return), an optional `/`, optional ASCII whitespace, then the tag name in
// any case.
func opensDelimiter(rest string) bool {
	p := skipSpaces(rest, 0)
	if p < len(rest) && rest[p] == '/' {
		p = skipSpaces(rest, p+1)
	}
	return len(rest)-p >= len(envelopeTag) && asciiFoldEqual(rest[p:p+len(envelopeTag)], envelopeTag)
}

// asciiFoldEqual is Rust's eq_ignore_ascii_case: ASCII letters only, never
// a Unicode fold (strings.EqualFold would also match the Kelvin sign).
func asciiFoldEqual(a, lower string) bool {
	if len(a) != len(lower) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// skipSpaces skips the bytes Rust's u8::is_ascii_whitespace accepts.
func skipSpaces(s string, p int) int {
	for p < len(s) {
		switch s[p] {
		case ' ', '\t', '\n', '\f', '\r':
			p++
		default:
			return p
		}
	}
	return p
}
