package mask

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestLookalikeValuesAreMaskedWhole: a value in full-width forms or split by
// invisible characters becomes one token, look-alike characters included,
// and the text around it is kept (issue 3295).
func TestLookalikeValuesAreMaskedWhole(t *testing.T) {
	fullWidth := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if r > ' ' && r < 0x7F {
				r += 0xFEE0
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	for _, tc := range []struct{ text, want string }{
		{"ｊａｎｅ＠ｃｏｒｐ．ｉｏ and jane@corp.io", "[email] and [email]"},
		{"tel ＋４４ ２０ ７９４６ ０９５８ ok", "tel [phone] ok"},
		{"card 4111\u200b1111\u200b1111\u200b1111.", "card [card]."},
		{"口座 DE89\u30003704\u30000044\u30000532\u30000130\u300000 です", "口座 [iban] です"},
		{"mail jane\u00ad@corp.io", "mail [email]"},
		{"\u200bjane@corp.io\u200b", "\u200b[email]"},
		{"token " + fullWidth(ghToken) + " used", "token [secret] used"},
		{"id " + awsKeyID[:8] + "\u200b" + awsKeyID[8:] + " end", "id [secret] end"},
	} {
		got, found := Mask(tc.text)
		if !found || got != tc.want {
			t.Errorf("Mask(%q) = %q, %v; want %q", tc.text, got, found, tc.want)
		}
	}
}

// TestFoldMapsBackOnRuneBoundaries: every folded range maps to an original
// range on rune boundaries whose own fold is the folded range.
func TestFoldMapsBackOnRuneBoundaries(t *testing.T) {
	pieces := []string{"a", "4", " ", "@", "[", "é", "日", "４", "＠", "\u3000", "\u200b", "\u00ad", "\ufeff", "\U0001F600", "\U000E0041"}
	rng := rand.New(rand.NewPCG(3295, 2))
	for range 300 {
		var b strings.Builder
		for range 1 + rng.IntN(16) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		in := b.String()
		ft, ok := foldLookalikes(in)
		if !ok {
			continue
		}
		var bounds []int
		for i := range ft.text {
			bounds = append(bounds, i)
		}
		bounds = append(bounds, len(ft.text))
		for x := range bounds {
			for y := x + 1; y < len(bounds); y++ {
				s, e := bounds[x], bounds[y]
				os, oe := ft.original(s, e)
				if os < 0 || oe > len(in) || os >= oe {
					t.Fatalf("%q [%d,%d) -> [%d,%d)", in, s, e, os, oe)
				}
				if !utf8.RuneStart(in[os]) || (oe < len(in) && !utf8.RuneStart(in[oe])) {
					t.Fatalf("%q [%d,%d) -> [%d,%d) splits a rune", in, s, e, os, oe)
				}
				back := in[os:oe]
				if f, changed := foldLookalikes(back); changed {
					back = f.text
				}
				if back != ft.text[s:e] {
					t.Fatalf("%q [%d,%d) -> %q, whose fold %q is not %q", in, s, e, in[os:oe], back, ft.text[s:e])
				}
			}
		}
	}
}

// TestFoldWorkIsBounded: the folded copy is never longer than the text, the
// map holds at most one segment per changed character plus one per copied
// run, and a text the fold does not change is not copied.
func TestFoldWorkIsBounded(t *testing.T) {
	for name, text := range map[string]string{
		"fullwidth digits": strings.Repeat("４", MaxInputBytes/3),
		"zero-width split": strings.Repeat("4\u200b", MaxInputBytes/4),
		"alternating":      strings.Repeat("a４\u200bé", MaxInputBytes/9),
	} {
		ft, ok := foldLookalikes(text)
		if !ok {
			t.Fatalf("%s: nothing folded", name)
		}
		changed := 0
		for _, r := range text {
			if _, wide := foldWidth(r); wide || foldDrops(r) {
				changed++
			}
		}
		if len(ft.text) > len(text) || len(ft.segs) > 2*changed+1 {
			t.Errorf("%s: %d bytes from %d, %d segments for %d changes", name, len(ft.text), len(text), len(ft.segs), changed)
		}
	}
	for _, s := range []string{"plain ascii", "日本語 é ✓"} {
		if _, ok := foldLookalikes(s); ok {
			t.Errorf("fold(%q) changed a text it has nothing to fold in", s)
		}
	}
}

// TestFoldMatchesTheGateway: the fold is a port of the gateway's
// (services/elitea-llm-gateway/internal/guardrail/lookalike.go); these
// vectors are the gateway's TestFoldLookalikesReadsFullWidthAndDropsInvisible.
func TestFoldMatchesTheGateway(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ｊａｎｅ＠ｃｏｒｐ．ｉｏ", "jane@corp.io"},
		{"＋４４\u3000２０", "+44 20"},
		{"4111\u200b1111\u200c2\u200d3\u2060\ufeff4", "41111111234"},
		{"jane\u00ad@corp.io", "jane@corp.io"},
		{"日本 ４ é", "日本 4 é"},
		{"a\u202eb", "ab"},
	} {
		got, ok := foldLookalikes(tc.in)
		if !ok || got.text != tc.want {
			t.Errorf("fold(%q) = %q, %v; want %q", tc.in, got.text, ok, tc.want)
		}
	}
}

// TestFoldSetMatchesTheGateway: the characters the fold changes are the ones
// the gateway's shared file lists (its TestFoldSetMatchesTheSharedFile reads
// it too), so the masker never reads fewer look-alikes than the gateway.
func TestFoldSetMatchesTheGateway(t *testing.T) {
	raw, err := os.ReadFile("../../../../../elitea-llm-gateway/internal/guardrail/testdata/lookalike_fold_set.json")
	if err != nil {
		t.Fatalf("read the shared fold set: %v", err)
	}
	var doc struct {
		Wide [][2]int `json:"wide"`
		Drop [][2]int `json:"drop"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ranges := func(pred func(rune) bool) [][2]int {
		var out [][2]int
		for r := rune(0); r <= utf8.MaxRune; r++ {
			if !pred(r) {
				continue
			}
			if n := len(out); n > 0 && out[n-1][1] == int(r)-1 {
				out[n-1][1] = int(r)
			} else {
				out = append(out, [2]int{int(r), int(r)})
			}
		}
		return out
	}
	if got := ranges(func(r rune) bool { _, ok := foldWidth(r); return ok }); !slices.Equal(got, doc.Wide) {
		t.Errorf("full-width set %v, the gateway's file says %v", got, doc.Wide)
	}
	if got := ranges(foldDrops); !slices.Equal(got, doc.Drop) {
		t.Errorf("dropped set %v, the gateway's file says %v", got, doc.Drop)
	}
}

// TestLookalikeMaskCoversTheUnion: where a folded finding and a finding read
// as written overlap, the mask covers both, so no tail of a value split by
// an invisible character is left in the clear; a value that runs to the end
// of the text takes the trailing invisible characters with it.
func TestLookalikeMaskCoversTheUnion(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"call +44 20 7946\u200b0958", "call [phone]"},
		{"see\u200bjane@corp.io now", "[email] now"},
		{"card 4111\u200b1111\u200b1111\u200b1111\u200b", "card [card]"},
	} {
		if got, _ := Mask(tc.text); got != tc.want {
			t.Errorf("Mask(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}
