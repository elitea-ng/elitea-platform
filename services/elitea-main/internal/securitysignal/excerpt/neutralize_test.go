package excerpt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The shared conformance files of the untrusted envelope (E1.16 and E7.5).
// The Rust writer and the gateway read the same bytes; the lock pins them.
const fixtures = "../../../../../libs/rust/agent-runtime/tests/fixtures"

func lockedFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtures, name))
	if err != nil {
		t.Fatalf("read the shared vector file %s: %v (if it moved, update this path; do not delete the pin)", name, err)
	}
	lockRaw, err := os.ReadFile(filepath.Join(fixtures, "untrusted_conformance.lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(lockRaw, &lock); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != lock.Files[name] {
		t.Fatalf("%s differs from the conformance lock", name)
	}
	return raw
}

// Neutralize gives the Rust neutraliser's output on every shared vector,
// and a second pass changes nothing.
func TestNeutralizeMatchesTheSharedVectors(t *testing.T) {
	var file struct {
		Cases []struct {
			Name        string `json:"name"`
			Input       string `json:"input"`
			Neutralized string `json:"neutralized"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(lockedFixture(t, "untrusted_neutralize_vectors.json"), &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no neutraliser vectors")
	}
	for _, c := range file.Cases {
		got := Neutralize(c.Input)
		if got != c.Neutralized {
			t.Errorf("%s: Neutralize = %q, want %q", c.Name, got, c.Neutralized)
		}
		if again := Neutralize(got); again != got {
			t.Errorf("%s: a second pass changed the text", c.Name)
		}
	}
}

// The step vectors of E7.5: the stored content neutralised holds the span at
// the locator's range, which is what Build slices.
func TestNeutralizedRangeOfTheStepVectors(t *testing.T) {
	for _, c := range stepVectors(t) {
		text := Neutralize(c.Input.Content)
		if got := text[c.NeutralizedStart:c.NeutralizedEnd]; got != c.Span {
			t.Errorf("%s: neutralised range holds %q, want %q", c.Name, got, c.Span)
		}
		if got := c.Input.Content[c.StoredStart:c.StoredEnd]; got != c.Span {
			t.Errorf("%s: stored range holds %q, want %q", c.Name, got, c.Span)
		}
	}
}

type stepVector struct {
	Name  string `json:"name"`
	Input struct {
		Content string `json:"content"`
	} `json:"input"`
	Span             string `json:"span"`
	StoredStart      int    `json:"stored_start"`
	StoredEnd        int    `json:"stored_end"`
	NeutralizedStart int    `json:"neutralized_start"`
	NeutralizedEnd   int    `json:"neutralized_end"`
}

func stepVectors(t *testing.T) []stepVector {
	t.Helper()
	var file struct {
		Cases []stepVector `json:"cases"`
	}
	if err := json.Unmarshal(lockedFixture(t, "untrusted_step_vectors.json"), &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no step vectors")
	}
	return file.Cases
}

func TestNeutralizeRules(t *testing.T) {
	for in, want := range map[string]string{
		"plain text":               "plain text",
		"a < b":                    "a < b",
		"<UnTrusted x>":            "&lt;UnTrusted x>",
		"< \t/ \nuntrusted>":       "&lt; \t/ \nuntrusted>",
		"<untruste":                "<untruste",
		"<Kuntrusted":              "<Kuntrusted",
		"<untrusted-attachment-0>": "&lt;untrusted-attachment-0>",
		strings.Repeat("<", 3):     "<<<",
	} {
		if got := Neutralize(in); got != want {
			t.Errorf("Neutralize(%q) = %q, want %q", in, got, want)
		}
	}
}
