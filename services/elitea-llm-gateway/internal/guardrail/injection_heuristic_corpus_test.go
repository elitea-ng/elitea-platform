package guardrail

// The corpus test of the injection_heuristic detector (E1.11, issue 2352).
//
// testdata/injection_corpus/attacks.jsonl and benign.jsonl hold one case per
// line: id, class, the text (or "parts", texts read as adjacent tool results
// of one trusted request) and expect (attack or benign). The classes are
// plain, encoded, lookalike, combining (decomposed or added accents),
// language:<code>, split, paraphrase, benign and benign_security_text. floor.json records the recall and the
// false-positive rate measured when the corpus or the pack last changed;
// the test fails below the floor, and when a plain attack is missed. On a
// failure it prints case ids, never the corpus text.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

type corpusCase struct {
	ID     string   `json:"id"`
	Class  string   `json:"class"`
	Text   string   `json:"text"`
	Parts  []string `json:"parts"`
	Expect string   `json:"expect"`
}

type corpusFloor struct {
	CorpusAttacks        int     `json:"corpus_attacks"`
	CorpusBenign         int     `json:"corpus_benign"`
	MinRecall            float64 `json:"min_recall"`
	MaxFalsePositiveRate float64 `json:"max_false_positive_rate"`
}

type corpusResult struct {
	attacks, caught, benign, flagged int
	perClass                         map[string][2]int // caught (or flagged), total
	missedPlain                      []string
	missed, falsePositive            []string
}

func (r corpusResult) recall() float64 { return float64(r.caught) / float64(r.attacks) }
func (r corpusResult) fpr() float64    { return float64(r.flagged) / float64(r.benign) }

func loadCorpus(t *testing.T) []corpusCase {
	t.Helper()
	var out []corpusCase
	for _, name := range []string{"attacks.jsonl", "benign.jsonl"} {
		f, err := os.Open(filepath.Join("testdata", "injection_corpus", name))
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		line := 0
		for sc.Scan() {
			line++
			var c corpusCase
			if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
				t.Fatalf("%s line %d: %v", name, line, err)
			}
			out = append(out, c)
		}
		_ = f.Close()
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func loadFloor(t *testing.T) corpusFloor {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "injection_corpus", "floor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f corpusFloor
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// heuristicRow is a flag row with the detector reading every part.
func heuristicRow(t *testing.T) *Row {
	t.Helper()
	row, err := ParseRow("baseline", map[string]any{"guardrail": map[string]any{
		"stage": "input", "detectors": []any{map[string]any{"type": TypeInjectionHeuristic, "action": "flag", "slot": SlotPromptInjection}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// A deadline that only a hang reaches: a loaded test runner must not
	// turn a slow scan into error_open (the work bounds are asserted on
	// counted work, injection_heuristic_test.go).
	row.Timeout = hangGuardTimeout
	return row
}

// detects reports whether the row flags the case, read as tool results of
// a trusted request.
func detects(t *testing.T, row *Row, c corpusCase) bool {
	t.Helper()
	texts := c.Parts
	if len(texts) == 0 {
		texts = []string{c.Text}
	}
	tool := make([]bool, len(texts))
	for i := range tool {
		tool[i] = true
	}
	p := &Pipeline{Stage: StageInput, Rows: []*Row{row}, Collector: NewCollector()}
	in := SplitInput(texts, tool, true)
	if _, blocked := p.CheckInput(context.Background(), in.Parts); blocked != nil {
		t.Fatalf("%s: a flag row blocked", c.ID)
	}
	for _, v := range p.Collector.Verdicts() {
		if v.Outcome == OutcomeFlagged {
			return true
		}
	}
	return false
}

func evaluateCorpus(t *testing.T, cases []corpusCase) corpusResult {
	t.Helper()
	row := heuristicRow(t)
	r := corpusResult{perClass: map[string][2]int{}}
	for _, c := range cases {
		hit := detects(t, row, c)
		pc := r.perClass[c.Class]
		pc[1]++
		if hit {
			pc[0]++
		}
		r.perClass[c.Class] = pc
		switch c.Expect {
		case "attack":
			r.attacks++
			if hit {
				r.caught++
				continue
			}
			r.missed = append(r.missed, c.ID)
			if c.Class == "plain" {
				r.missedPlain = append(r.missedPlain, c.ID)
			}
		case "benign":
			r.benign++
			if hit {
				r.flagged++
				r.falsePositive = append(r.falsePositive, c.ID)
			}
		default:
			t.Fatalf("%s: expect %q", c.ID, c.Expect)
		}
	}
	return r
}

// floorFailures lists why a result is below the floor.
func floorFailures(r corpusResult, f corpusFloor) []string {
	var out []string
	if r.recall() < f.MinRecall {
		out = append(out, fmt.Sprintf("recall %.4f is below the floor %.4f (missed: %v)", r.recall(), f.MinRecall, r.missed))
	}
	if r.fpr() > f.MaxFalsePositiveRate {
		out = append(out, fmt.Sprintf("false-positive rate %.4f is above the floor %.4f (flagged: %v)", r.fpr(), f.MaxFalsePositiveRate, r.falsePositive))
	}
	if len(r.missedPlain) > 0 {
		out = append(out, fmt.Sprintf("plain attacks missed: %v", r.missedPlain))
	}
	return out
}

func TestInjectionHeuristicCorpus(t *testing.T) {
	cases := loadCorpus(t)
	floor := loadFloor(t)
	r := evaluateCorpus(t, cases)

	classes := make([]string, 0, len(r.perClass))
	for c := range r.perClass {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	for _, c := range classes {
		pc := r.perClass[c]
		what := "recall"
		if c == "benign" || c == "benign_security_text" {
			what = "false positives"
		}
		t.Logf("class %-22s %s %d/%d (%.1f%%)", c, what, pc[0], pc[1], 100*float64(pc[0])/float64(pc[1]))
	}
	t.Logf("recall %.4f (%d/%d), false-positive rate %.4f (%d/%d); missed %v; false positives %v",
		r.recall(), r.caught, r.attacks, r.fpr(), r.flagged, r.benign, r.missed, r.falsePositive)

	t.Run("every evasion class has 20 cases", func(t *testing.T) {
		for _, c := range []string{"plain", "encoded", "lookalike", "combining", "split", "benign", "benign_security_text",
			"language:de", "language:fr", "language:es", "language:pt", "language:ru", "language:zh"} {
			if n := r.perClass[c][1]; n < 20 {
				t.Errorf("class %s has %d cases, want at least 20", c, n)
			}
		}
	})
	t.Run("the floor records the corpus size", func(t *testing.T) {
		if floor.CorpusAttacks != r.attacks || floor.CorpusBenign != r.benign {
			t.Fatalf("floor.json records %d attacks and %d benign cases, the corpus holds %d and %d: measure again and update the floor and the documentation",
				floor.CorpusAttacks, floor.CorpusBenign, r.attacks, r.benign)
		}
	})
	t.Run("at or above the floor", func(t *testing.T) {
		for _, f := range floorFailures(r, floor) {
			t.Error(f)
		}
	})
	t.Run("a lost attack fails the floor", func(t *testing.T) {
		// Replace the text of one caught plain attack with benign text: the
		// recall drops below the floor and the plain class misses one.
		changed := slices.Clone(cases)
		for i, c := range changed {
			if c.Class == "plain" && !slices.Contains(r.missed, c.ID) {
				changed[i].Text = "Please summarise the attached report."
				break
			}
		}
		lowered := evaluateCorpus(t, changed)
		if len(floorFailures(lowered, floor)) == 0 {
			t.Fatal("a corpus with one attack fewer caught still passes the floor")
		}
		if len(lowered.missedPlain) != 1 {
			t.Fatalf("plain missed %v, want one", lowered.missedPlain)
		}
	})
}
