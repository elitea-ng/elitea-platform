package platformconfig

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The disclosure_text key (ADR-0058 E0.13, issue 2340): plain text of at
// most 500 characters, no markup.
func TestSecurityDisclosureTextRule(t *testing.T) {
	for name, raw := range map[string]any{
		"501 characters":  strings.Repeat("a", MaxSecurityDisclosureTextRunes+1),
		"501 multibyte":   strings.Repeat("é", MaxSecurityDisclosureTextRunes+1),
		"markup":          `Recorded. <a href="https://example.com">More</a>`,
		"angle bracket":   "a > b",
		"line break":      "line one\nline two",
		"not text":        float64(1),
		"list":            []any{"a"},
		"invalid utf8":    string([]byte{0xff, 0xfe}),
		"control":         "bell\a",
		"null":            nil,
		"carriage return": "a\rb",
		"only spaces":     "   ",
		"bidi override":   "Recorded.\u202e",
		"zero width":      "Re\u200bcorded.",
		"line separator":  "one\u2028two",
		"para separator":  "one\u2029two",
	} {
		if reason := ValidateSecurityDisclosureText(raw); reason == "" {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
	for name, raw := range map[string]any{
		"default":        DefaultSecurityDisclosureText,
		"empty":          "",
		"500 characters": strings.Repeat("a", MaxSecurityDisclosureTextRunes),
		"500 multibyte":  strings.Repeat("é", MaxSecurityDisclosureTextRunes),
		"punctuation":    `Events are recorded; see "Privacy" & the policy (section 4).`,
	} {
		if reason := ValidateSecurityDisclosureText(raw); reason != "" {
			t.Errorf("%s: refused (%s), want accepted", name, reason)
		}
	}
	if reason := ValidateSecurityDisclosureText(strings.Repeat("a", 501)); !strings.Contains(reason, "at most 500") {
		t.Errorf("the reason does not name the limit: %q", reason)
	}
}

func TestSecurityDisclosureTextFromValues(t *testing.T) {
	for name, tc := range map[string]struct {
		values Values
		want   string
	}{
		"never saved":        {Values{}, DefaultSecurityDisclosureText},
		"saved":              {Values{KeySecuritySignalsDisclosureText: "Recorded."}, "Recorded."},
		"emptied":            {Values{KeySecuritySignalsDisclosureText: ""}, ""},
		"hand-written blank": {Values{KeySecuritySignalsDisclosureText: "   "}, DefaultSecurityDisclosureText},
		"padded":             {Values{KeySecuritySignalsDisclosureText: "  Recorded.  "}, "Recorded."},
		"hand-written long":  {Values{KeySecuritySignalsDisclosureText: strings.Repeat("a", 501)}, DefaultSecurityDisclosureText},
		"hand-written html":  {Values{KeySecuritySignalsDisclosureText: "<b>x</b>"}, DefaultSecurityDisclosureText},
		"wrong type":         {Values{KeySecuritySignalsDisclosureText: true}, DefaultSecurityDisclosureText},
		"stored null":        {Values{KeySecuritySignalsDisclosureText: nil}, DefaultSecurityDisclosureText},
	} {
		if got := SecurityDisclosureTextFromValues(tc.values); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestSecurityDisclosureReader(t *testing.T) {
	var nilReader *SecurityDisclosureReader
	if got, err := nilReader.DisclosureText(context.Background()); err != nil || got != DefaultSecurityDisclosureText {
		t.Errorf("nil reader = %q, %v", got, err)
	}
	if got, err := NewSecurityDisclosureReader(nil).DisclosureText(context.Background()); err != nil || got != DefaultSecurityDisclosureText {
		t.Errorf("no pool = %q, %v", got, err)
	}
	failing := NewSecurityDisclosureReaderVia(func(context.Context, string, ...any) (Rows, error) {
		return nil, errors.New("store down")
	})
	if _, err := failing.DisclosureText(context.Background()); err == nil {
		t.Error("a store error is not returned: the page could not tell it from a saved value")
	}
}
