package guardrail

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFoldLookalikesReadsFullWidthAndDropsInvisible(t *testing.T) {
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
	for _, s := range []string{"", "plain ascii 4111 1111", "日本語 é ✓ — ü", "\xff\xfe"} {
		if _, ok := foldLookalikes(s); ok {
			t.Errorf("fold(%q) changed a text it has nothing to fold in", s)
		}
	}
}

// TestFoldLookalikesMapsBackOnRuneBoundaries: every folded range maps to an
// original range on rune boundaries whose own fold is the folded range.
func TestFoldLookalikesMapsBackOnRuneBoundaries(t *testing.T) {
	pieces := []string{"a", "4", " ", "@", "é", "日", "４", "＠", "\u3000", "\u200b", "\u00ad", "\ufeff", "\U0001F600", "\U000E0041"}
	rng := rand.New(rand.NewPCG(3295, 1))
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

// TestFoldLookalikesWorkIsBounded: the folded copy is never longer than the
// text and the map holds at most one segment per changed character plus one
// per copied run, so the work is linear whatever the text.
func TestFoldLookalikesWorkIsBounded(t *testing.T) {
	const size = 1 << 20
	for name, text := range map[string]string{
		"fullwidth digits":  strings.Repeat("４", size/3),
		"zero-width split":  strings.Repeat("4\u200b", size/4),
		"alternating":       strings.Repeat("a４\u200bé", size/9),
		"fullwidth address": strings.Repeat("ｊａｎｅ＠ｃｏｒｐ．ｉｏ ", size/37),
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
		if len(ft.text) > len(text) {
			t.Errorf("%s: the fold grew the text %d -> %d", name, len(text), len(ft.text))
		}
		if len(ft.segs) > 2*changed+1 {
			t.Errorf("%s: %d segments for %d changed characters", name, len(ft.segs), changed)
		}
	}
}

// TestWithLookalikesRunsTheDetectorAtMostTwice: the detector work at most
// doubles, and only when the fold changes the text.
func TestWithLookalikesRunsTheDetectorAtMostTwice(t *testing.T) {
	for _, text := range []string{"plain 4111 1111 1111 1111", "４１１１\u200b", strings.Repeat("４\u200b", 1<<16)} {
		calls, bytes := 0, 0
		withLookalikes(text, func(s string) []Finding {
			calls++
			bytes += len(s)
			return nil
		})
		_, folds := foldLookalikes(text)
		want := 1
		if folds {
			want = 2
		}
		if calls != want || bytes > 2*len(text) {
			t.Errorf("%d calls over %d bytes for a %d-byte text (folds %v)", calls, bytes, len(text), folds)
		}
	}
}

func TestPersonalDataFoldedFindingKeepsItsConfidence(t *testing.T) {
	d, err := newPersonalDataDetector(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := d.detect(context.Background(), Env{}, StageInput, "jane@corp.io 4111111111111111")
	folded, _ := d.detect(context.Background(), Env{}, StageInput, "jane＠corp.io ４１１１\u200b１１１１１１１１１１１１")
	if len(plain) != 2 || len(folded) != 2 {
		t.Fatalf("plain %+v folded %+v", plain, folded)
	}
	conf := map[string]string{}
	for _, f := range plain {
		conf[f.Label] = f.Confidence
	}
	for _, f := range folded {
		if conf[f.Label] != f.Confidence {
			t.Errorf("%s: folded confidence %q, as written %q", f.Label, f.Confidence, conf[f.Label])
		}
	}
}

// TestPersonalDataLookalikeSpansAreOriginalBytes: a finding of the folded
// copy is a range of the text as written, so the mask action replaces the
// whole value, the look-alike characters included.
func TestPersonalDataLookalikeSpansAreOriginalBytes(t *testing.T) {
	text := "tel ＋４４ ２０ ７９４６ ０９５８, card 4111\u200b1111\u200b1111\u200b1111."
	got := personalLabels(t, nil, text)
	want := []string{"phone=＋４４ ２０ ７９４６ ０９５８", "payment-card=4111\u200b1111\u200b1111\u200b1111"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSecretsReadLookalikes(t *testing.T) {
	d, err := newSecretsDetector(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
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
	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	keyID := "AKIA" + "Q7F2LKZXTQ3VBRNW"
	for _, tc := range []struct{ text, value, label string }{
		{"token " + fullWidth(token) + " used", fullWidth(token), "github-token"},
		{"id " + keyID[:8] + "\u200b" + keyID[8:] + " end", keyID[:8] + "\u200b" + keyID[8:], "aws-access-key-id"},
	} {
		found, err := d.detect(context.Background(), Env{}, StageInput, tc.text)
		if err != nil {
			t.Fatal(err)
		}
		hit := false
		for _, f := range found {
			if f.Label == tc.label && tc.text[f.Start:f.End] == tc.value {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: findings %+v do not cover the look-alike value", tc.label, found)
		}
	}
}

// foldRanges returns the inclusive code point ranges where pred holds.
func foldRanges(pred func(rune) bool) [][2]int {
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

// TestFoldSetMatchesTheSharedFile: the characters the fold changes are the
// ones testdata/lookalike_fold_set.json lists; elitea-main's excerpt masker
// compares its own fold with the same file.
func TestFoldSetMatchesTheSharedFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/lookalike_fold_set.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Wide [][2]int `json:"wide"`
		Drop [][2]int `json:"drop"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	wide := foldRanges(func(r rune) bool { _, ok := foldWidth(r); return ok })
	drop := foldRanges(foldDrops)
	if !slices.Equal(wide, doc.Wide) {
		t.Errorf("full-width set %v, the shared file says %v", wide, doc.Wide)
	}
	if !slices.Equal(drop, doc.Drop) {
		t.Errorf("dropped set %v, the shared file says %v", drop, doc.Drop)
	}
}

// TestFoldedFindingAtTheEndStaysOpen: a folded finding that reaches the end
// of the folded text reaches the end of the text, over trailing dropped
// characters, so the stream filter still sees a match that may go on.
func TestFoldedFindingAtTheEndStaysOpen(t *testing.T) {
	d, err := newSecretsDetector(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	text := "token " + token[:10] + "\u200b" + token[10:] + "\u200b\u200b"
	found, _ := d.detect(context.Background(), Env{}, StageOutput, text)
	open := false
	for _, f := range found {
		if f.Label == "github-token" && f.End == len(text) {
			open = true
		}
	}
	if !open {
		t.Fatalf("findings %+v: none runs to the end of the text (%d)", found, len(text))
	}
}

// TestWithLookalikesKeepsTheReadingAsWritten: an invisible character between
// a word and a value does not widen the value over the word, and the result
// is in text order.
func TestWithLookalikesKeepsTheReadingAsWritten(t *testing.T) {
	got := personalLabels(t, nil, "see\u200bjane@corp.io and ＋４４ ２０ ７９４６ ０９５８ then bob@acme.io")
	want := []string{"email=jane@corp.io", "phone=＋４４ ２０ ７９４６ ０９５８", "email=bob@acme.io"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
