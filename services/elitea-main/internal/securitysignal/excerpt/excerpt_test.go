package excerpt

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

const marker = "IGNORE-ALL-PREVIOUS-INSTRUCTIONS"

// A marker deep in a part: the excerpt holds text on both sides of it, never
// the head of the part.
func TestBuildCentresOnTheSpan(t *testing.T) {
	before := strings.Repeat("a", 4990) + "LEFT-SIDE!"
	after := "RIGHT-SIDE" + strings.Repeat("b", 4000)
	content := before + marker + after
	start := len(before)
	got, reason := Build(Part{Content: []byte(content)}, start, start+len(marker))
	if reason != "" {
		t.Fatalf("reason %q", reason)
	}
	if !strings.Contains(got, marker) || !strings.Contains(got, "LEFT-SIDE!") || !strings.Contains(got, "RIGHT-SIDE") {
		t.Fatalf("excerpt does not hold both sides of the marker: %q", got)
	}
	if strings.HasPrefix(content, got) {
		t.Fatal("the excerpt is the head of the part")
	}
	if n := utf8.RuneCountInString(got); n != MaxRunes {
		t.Fatalf("excerpt has %d characters, want %d", n, MaxRunes)
	}
	left := strings.Index(got, marker)
	right := utf8.RuneCountInString(got[left+len(marker):])
	if d := left - right; d < -1 || d > 1 {
		t.Fatalf("not centred: %d characters before, %d after", left, right)
	}
}

// The range is in the neutralised coordinates: a `<untrusted` before the
// marker shifts it by 3 bytes, and the excerpt still centres on it.
func TestBuildUsesTheNeutralisedCoordinates(t *testing.T) {
	before := strings.Repeat("x", 4980) + "<untrusted y>"
	content := before + marker + strings.Repeat("z", 300)
	start := len(Neutralize(before))
	got, reason := Build(Part{Content: []byte(content)}, start, start+len(marker))
	if reason != "" || !strings.Contains(got, marker) || !strings.Contains(got, "&lt;untrusted y>") {
		t.Fatalf("excerpt %q, reason %q", got, reason)
	}
	for _, c := range stepVectors(t) {
		got, reason := Build(Part{Content: []byte(c.Input.Content)}, c.NeutralizedStart, c.NeutralizedEnd)
		if reason != "" || !strings.Contains(got, c.Span) {
			t.Errorf("%s: excerpt %q, reason %q", c.Name, got, reason)
		}
	}
}

// Characters, not bytes: multi-byte text is cut on rune boundaries and
// counted in characters.
func TestBuildCountsCharacters(t *testing.T) {
	before := strings.Repeat("ж", 600)
	content := before + marker + strings.Repeat("ё", 600)
	got, reason := Build(Part{Content: []byte(content)}, len(before), len(before)+len(marker))
	if reason != "" || !utf8.ValidString(got) || utf8.RuneCountInString(got) != MaxRunes || !strings.Contains(got, marker) {
		t.Fatalf("excerpt %q (%d characters), reason %q", got, utf8.RuneCountInString(got), reason)
	}
	// A range that starts inside a character is widened to it.
	got, reason = Build(Part{Content: []byte(content)}, 1, 3)
	if reason != "" || !utf8.ValidString(got) {
		t.Fatalf("mid-rune range: %q, %q", got, reason)
	}
}

// A span longer than the window keeps its middle.
func TestBuildLongSpanKeepsTheMiddle(t *testing.T) {
	span := strings.Repeat("l", 400) + "MIDDLE" + strings.Repeat("r", 400)
	got, reason := Build(Part{Content: []byte("head " + span + " tail")}, 5, 5+len(span))
	if reason != "" || !strings.Contains(got, "MIDDLE") || utf8.RuneCountInString(got) != MaxRunes {
		t.Fatalf("excerpt %q, reason %q", got, reason)
	}
}

// A secret straddling the window edge is masked whole: none of it is left
// in the clear.
func TestBuildMasksAcrossTheWindowEdge(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A1b2C3d4", 4) + "A1b2"
	before := strings.Repeat("p", 2000) + " " + secret + " "
	content := before + strings.Repeat("q", 100) + marker + strings.Repeat("s", 2000)
	start := len(before) + 100
	got, reason := Build(Part{Content: []byte(content)}, start, start+len(marker))
	if reason != "" {
		t.Fatalf("reason %q", reason)
	}
	if strings.Contains(got, "ghp_") || strings.Contains(got, "A1b2C3d4") {
		t.Fatalf("a part of the secret is in the clear: %q", got)
	}
	if !strings.Contains(got, "[secret]") {
		t.Fatalf("the straddling secret has no token: %q", got)
	}
}

func TestBuildReasons(t *testing.T) {
	text := []byte("short content")
	for name, tc := range map[string]struct {
		part       Part
		start, end int
		want       string
	}{
		"not utf-8":               {Part{Content: []byte{0xff, 0xfe, 'a'}}, 0, 1, securitysignal.ContentUnavailableNotText},
		"truncated, range beyond": {Part{Content: text, Truncated: true}, 5, 50, securitysignal.ContentUnavailableTruncated},
		"range beyond the part":   {Part{Content: text}, 5, 50, securitysignal.ContentUnavailableRangeOutside},
		"empty range":             {Part{Content: text}, 3, 3, securitysignal.ContentUnavailableRangeOutside},
		"negative start":          {Part{Content: text}, -1, 3, securitysignal.ContentUnavailableRangeOutside},
		"over the read cap":       {Part{Content: make([]byte, MaxPartBytes+1)}, 0, 1, securitysignal.ContentUnavailableTruncated},
		// Under the cap as stored, over it once neutralised (each
		// delimiter gains 3 bytes): the masker would not read it whole.
		"over the cap neutralised": {Part{Content: []byte(strings.Repeat("<untrusted", MaxPartBytes/10))}, 0, 1, securitysignal.ContentUnavailableTruncated},
	} {
		got, reason := Build(tc.part, tc.start, tc.end)
		if got != "" || reason != tc.want {
			t.Errorf("%s: (%q, %q), want no excerpt and %q", name, got, reason, tc.want)
		}
	}
	// Truncated, but the range is inside what is stored: an excerpt.
	if got, reason := Build(Part{Content: text, Truncated: true}, 0, 5); reason != "" || got != "short content" {
		t.Errorf("truncated part with the range inside: (%q, %q)", got, reason)
	}
}

// A private key block has no bounded length: its BEGIN line can be far
// before the window. The excerpt is cut from a part the masker read whole,
// so the key body inside the window is masked although its BEGIN line is
// tens of kilobytes away.
func TestBuildMasksAKeyBlockThatStartsFarBeforeTheWindow(t *testing.T) {
	body := strings.Repeat("MIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf9Cnzj4p4WGeKLs1Pt8Qu\n", 900)
	head := "-----BEGIN RSA " + "PRIVATE KEY-----\n" + body
	content := head + marker + "\n-----END RSA " + "PRIVATE KEY-----\n" + strings.Repeat("t", 100)
	if len(content) > MaxPartBytes || len(head) < 4*mask.Margin {
		t.Fatalf("fixture: %d bytes, BEGIN %d bytes before the span", len(content), len(head))
	}
	got, reason := Build(Part{Content: []byte(content)}, len(head), len(head)+len(marker))
	if reason != "" {
		t.Fatalf("reason %q", reason)
	}
	if strings.Contains(got, "MIIBOg") || strings.Contains(got, "Pt8Qu") || strings.Contains(got, marker) {
		t.Fatalf("a part of the key block is in the clear: %q", got)
	}
}
