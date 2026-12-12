package excerpt

import (
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// MaxRunes is the length of an excerpt in characters (Unicode code points,
// the unit of the schema's maxLength).
const MaxRunes = 256

// MaxPartBytes bounds the part Build makes an excerpt of: the masker's
// whole-text bound (mask.MaxInputBytes, 64 KiB), measured on the
// neutralised part. Every excerpt is cut from a part the masker read whole,
// so a credential whose match has no bounded length (a private key block)
// is recognised wherever it starts; a padded window would see only its
// middle. A larger part gives no excerpt, with the truncated reason.
const MaxPartBytes = mask.MaxInputBytes

// Part is one stored step side as the export read it.
type Part struct {
	// Content is the stored bytes, already checked against the row's digest.
	Content []byte
	// Truncated is the row's truncation flag: the worker stored a prefix.
	Truncated bool
}

// Build returns the masked excerpt of the byte range [start, end) of the
// neutralised part, and "" with the reason (a securitysignal
// ContentUnavailable* value) when there is none. It never guesses a span:
//
//   - not_text: the part is not valid UTF-8;
//   - truncated: the neutralised part is over MaxPartBytes, or it was
//     truncated when it was stored and the range ends past what it holds;
//   - range_outside: the range is empty, reversed, or not inside the
//     neutralised part.
//
// The window is centred on the span and widened on both sides to MaxRunes
// characters in total, on rune boundaries; a span longer than MaxRunes keeps
// its middle. The whole part is masked around the window (mask.MaskWindow,
// so a value that straddles an edge is masked whole) and the result is cut
// to MaxRunes characters.
func Build(p Part, start, end int) (string, string) {
	if len(p.Content) > MaxPartBytes {
		return "", securitysignal.ContentUnavailableTruncated
	}
	if !utf8.Valid(p.Content) {
		return "", securitysignal.ContentUnavailableNotText
	}
	text := Neutralize(string(p.Content))
	if len(text) > MaxPartBytes {
		// Neutralising widened the part past what the masker reads whole.
		return "", securitysignal.ContentUnavailableTruncated
	}
	switch {
	case start < 0 || end <= start:
		return "", securitysignal.ContentUnavailableRangeOutside
	case end > len(text) && p.Truncated:
		return "", securitysignal.ContentUnavailableTruncated
	case end > len(text):
		return "", securitysignal.ContentUnavailableRangeOutside
	}
	lo, hi := window(text, start, end)
	masked, _, err := mask.MaskWindow(text, lo, hi)
	if err != nil {
		// The bounds are on rune boundaries by construction; never leave
		// a window that was not masked.
		return "", securitysignal.ContentUnavailableRangeOutside
	}
	return trim(masked), ""
}

// window returns the byte bounds of at most MaxRunes characters centred on
// [start, end), on rune boundaries.
func window(text string, start, end int) (int, int) {
	lo, hi := runeFloor(text, start), runeCeil(text, end)
	span := utf8.RuneCountInString(text[lo:hi])
	if span >= MaxRunes {
		// Keep the middle MaxRunes characters of the span.
		drop := span - MaxRunes
		lo = forward(text, lo, drop/2)
		hi = backward(text, hi, drop-drop/2)
		return lo, hi
	}
	room := MaxRunes - span
	before := runesBefore(text, lo, room/2)
	after := runesAfter(text, hi, room-before)
	before = runesBefore(text, lo, room-after)
	return backward(text, lo, before), forward(text, hi, after)
}

// runesBefore counts at most n characters before byte p.
func runesBefore(text string, p, n int) int {
	count := 0
	for p > 0 && count < n {
		_, size := utf8.DecodeLastRuneInString(text[:p])
		p -= size
		count++
	}
	return count
}

// runesAfter counts at most n characters from byte p.
func runesAfter(text string, p, n int) int {
	count := 0
	for p < len(text) && count < n {
		_, size := utf8.DecodeRuneInString(text[p:])
		p += size
		count++
	}
	return count
}

// forward moves byte p n characters forward.
func forward(text string, p, n int) int {
	for ; n > 0 && p < len(text); n-- {
		_, size := utf8.DecodeRuneInString(text[p:])
		p += size
	}
	return p
}

// backward moves byte p n characters back.
func backward(text string, p, n int) int {
	for ; n > 0 && p > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(text[:p])
		p -= size
	}
	return p
}

// runeFloor moves p back to the start of the rune that holds it.
func runeFloor(text string, p int) int {
	for p > 0 && p < len(text) && !utf8.RuneStart(text[p]) {
		p--
	}
	return p
}

// runeCeil moves p forward to the next rune start.
func runeCeil(text string, p int) int {
	for p < len(text) && !utf8.RuneStart(text[p]) {
		p++
	}
	return p
}

// trim cuts a masked window to MaxRunes characters, evenly from both ends:
// a token that replaced a value may make it longer than the window.
func trim(s string) string {
	n := utf8.RuneCountInString(s)
	if n <= MaxRunes {
		return s
	}
	drop := n - MaxRunes
	lo := forward(s, 0, drop/2)
	hi := backward(s, len(s), drop-drop/2)
	return s[lo:hi]
}
