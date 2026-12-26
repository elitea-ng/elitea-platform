package pipelinedraft

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nasty is a pipeline whose text a round trip through Go values would change:
// comments, flow and block styles, leading zeros, an octal, a float with a
// trailing zero, a date, a literal block, a quoted key, odd spacing.
const nasty = `# the pipeline of the support desk
state:
  # the text to work on
  text: {type: str, value: hello}   # kept
  zip: {type: str, value: 00123}
  octal: {type: int, value: 0o17}
  ratio: {type: float, value: 1.0}
  when: {type: str, value: 2001-12-14}
  out: str
entry_point: first
nodes:
# first step
- id: first
  type: llm
  input:    [text]
  input_mapping:
    task: {type: fstring, value: "Draft: {text}"}   # the prompt
  output: [out]
  transition: second

# the code step
- id: second
  type: code
  language: python
  code:
    type: fixed
    value: |
      # not a comment of the document
      result = {"zip": "00123", "when": 2001-12-14}
      result
  input: [text]
  output: [out]
  structured_output: false
  transition: third
- id: third
  type: llm
  input: [out]
  input_mapping:
    task: {type: fstring, value: "Polish: {out}"}
  output: [out]
  transition: END
# the end of the file
`

func lines(s string) []string { return strings.SplitAfter(s, "\n") }

func mustDoc(t *testing.T, raw string) *Doc {
	t.Helper()
	doc, err := ParseDoc("flow", "", "chat", raw)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// assertOnlyBlockChanged checks that, outside the lines of one node, the
// patched text is the same bytes as the original.
func assertOnlyBlockChanged(t *testing.T, raw, patched, id string) {
	t.Helper()
	d, err := openText(raw)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := d.itemSpans()
	if err != nil {
		t.Fatal(err)
	}
	at := -1
	for i, item := range d.nodesSeq.Content {
		for k := 0; k+1 < len(item.Content); k += 2 {
			if item.Content[k].Value == "id" && item.Content[k+1].Value == id {
				at = i
			}
		}
	}
	if at < 0 {
		t.Fatalf("node %s not found", id)
	}
	before, after := lines(raw), lines(patched)
	head := spans[at].first
	for i := 0; i < head; i++ {
		if before[i] != after[i] {
			t.Fatalf("line %d before the changed node differs:\n%q\n%q", i+1, before[i], after[i])
		}
	}
	tail := len(before) - spans[at].content
	for i := 1; i <= tail; i++ {
		if before[len(before)-i] != after[len(after)-i] {
			t.Fatalf("line %d from the end differs:\n%q\n%q", i, before[len(before)-i], after[len(after)-i])
		}
	}
}

func TestPatchTextChangesOnlyTheLinesOfTheChangedNode(t *testing.T) {
	base := mustDoc(t, nasty)
	for _, id := range []string{"first", "second", "third"} {
		draft, touched, issues := ApplyOperations(base, []Operation{{Op: OpUpdateNode, NodeID: id, Set: map[string]any{"structured_output": true}}}, nil)
		if len(issues) != 0 || len(touched) != 1 {
			t.Fatal(issues)
		}
		patched, err := PatchText(nasty, base, draft)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		assertOnlyBlockChanged(t, nasty, patched, id)
		if !strings.Contains(patched, "structured_output: true") {
			t.Errorf("%s: the change is not in the text:\n%s", id, patched)
		}
		for _, kept := range []string{"zip: {type: str, value: 00123}", "0o17", "value: 1.0}", "2001-12-14}", "# kept", "# the code step", "# the end of the file"} {
			if !strings.Contains(patched, kept) {
				t.Errorf("%s: %q was lost", id, kept)
			}
		}
	}
}

func TestPatchTextKeepsTheNastyScalarsOfAChangedNodeThatWereNotTouched(t *testing.T) {
	base := mustDoc(t, nasty)
	draft, _, _ := ApplyOperations(base, []Operation{{Op: OpSetEdge, NodeID: "second", To: "first"}}, nil)
	patched, err := PatchText(nasty, base, draft)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patched, `result = {"zip": "00123", "when": 2001-12-14}`) || !strings.Contains(patched, "# not a comment of the document") {
		t.Fatalf("the literal block changed:\n%s", patched)
	}
	if !strings.Contains(patched, "transition: first") {
		t.Fatalf("the edge is not in the text:\n%s", patched)
	}
}

func TestPatchTextAddsAndRemovesNodesAndKeepsEveryOtherLine(t *testing.T) {
	base := mustDoc(t, nasty)
	draft, _, issues := ApplyOperations(base, []Operation{
		{Op: OpRemoveNode, NodeID: "second"},
		{Op: OpSetEdge, NodeID: "first", To: "third"},
		{Op: OpAddNode, Node: map[string]any{"id": "extra", "type": "llm", "input": []any{"text"}, "output": []any{"out"}, "transition": "END",
			"input_mapping": map[string]any{"task": map[string]any{"type": "fixed", "value": "x"}}}},
	}, nil)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	patched, err := PatchText(nasty, base, draft)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"# first step", "# the end of the file", "id: third", "- id: extra\n", "00123", "# kept"} {
		if !strings.Contains(patched, kept) {
			t.Errorf("%q is missing:\n%s", kept, patched)
		}
	}
	if strings.Contains(patched, "id: second") || strings.Contains(patched, "result = ") {
		t.Errorf("the removed node is still there:\n%s", patched)
	}
	// The third node's lines are the same bytes.
	third := nasty[strings.Index(nasty, "- id: third"):strings.Index(nasty, "# the end of the file")]
	if !strings.Contains(patched, third) {
		t.Errorf("the untouched node changed:\n%s", patched)
	}
}

func TestPatchTextStateEntriesAndTheEntryPoint(t *testing.T) {
	base := mustDoc(t, nasty)
	draft, _, issues := ApplyOperations(base, []Operation{
		{Op: OpSetState, Name: "fresh", Declaration: &Declaration{Type: "int", Value: 3}},
		{Op: OpSetState, Name: "ratio", Declaration: &Declaration{Type: "float"}},
		{Op: OpSetEntryPoint, NodeID: "third"},
	}, nil)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	patched, err := PatchText(nasty, base, draft)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"zip: {type: str, value: 00123}", "octal: {type: int, value: 0o17}", "# the text to work on", "text: {type: str, value: hello}   # kept", "when: {type: str, value: 2001-12-14}"} {
		if !strings.Contains(patched, kept) {
			t.Errorf("%q was lost:\n%s", kept, patched)
		}
	}
	if !strings.Contains(patched, "entry_point: third") || !strings.Contains(patched, "fresh:") {
		t.Fatalf("the change is not in the text:\n%s", patched)
	}
	again := mustDoc(t, patched)
	if again.State["fresh"] == nil || again.EntryPoint != "third" {
		t.Fatalf("state = %+v entry = %s", again.State, again.EntryPoint)
	}
}

// A set_state on a name that has a descriptor changes the type and the default
// and keeps what the declaration did not name, such as the reducer.
func TestSetStateKeepsTheReducerOfAnExistingDeclaration(t *testing.T) {
	raw := "state:\n  log: {type: list, reducer: append, value: []}\nentry_point: a\nnodes:\n- id: a\n  type: llm\n  transition: END\n"
	base := mustDoc(t, raw)
	draft, _, issues := ApplyOperations(base, []Operation{{Op: OpSetState, Name: "log", Declaration: &Declaration{Type: "list", Value: []any{"x"}}}}, nil)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	declared := draft.State["log"].(map[string]any)
	if declared["reducer"] != "append" {
		t.Fatalf("the reducer was lost: %+v", declared)
	}
	patched, err := PatchText(raw, base, draft)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patched, "reducer: append") {
		t.Fatalf("the reducer is not in the text:\n%s", patched)
	}
	diff := Diff(base, draft)
	if len(diff.StateChanged) != 1 || diff.StateChanged[0] != "log" {
		t.Fatalf("the changed declaration is not in the diff: %+v", diff)
	}
}

func TestPatchTextRefusesADocumentItCannotPatchSafely(t *testing.T) {
	base := "state:\n  a: str\nentry_point: a\nnodes:\n- id: a\n  type: llm\n  transition: END\n"
	cases := map[string]string{
		"anchor":          "state:\n  a: &x str\nentry_point: a\nnodes:\n- id: a\n  type: llm\n  transition: END\n",
		"alias":           "state:\n  a: &x str\n  b: *x\nentry_point: a\nnodes:\n- id: a\n  type: llm\n  transition: END\n",
		"merge key":       "base: &b {type: llm}\nstate: {}\nentry_point: a\nnodes:\n- <<: *b\n  id: a\n",
		"two documents":   base + "---\nstate: {}\n",
		"flow nodes":      "state: {}\nentry_point: a\nnodes: [{id: a, type: llm}]\n",
		"flow item":       "state: {}\nentry_point: a\nnodes:\n- {id: a, type: llm}\n",
		"non-mapping":     "state: {}\nentry_point: a\nnodes:\n- a\n",
		"flow state":      "state: {a: str}\nentry_point: a\nnodes:\n- id: a\n  type: llm\n",
		"windows endings": strings.ReplaceAll(base, "\n", "\r\n"),
		"not yaml":        "a: [\n",
	}
	for name, raw := range cases {
		if err := CheckPatchable(raw); !IsUnpatchable(err) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := CheckPatchable(base); err != nil {
		t.Errorf("a plain document is refused: %v", err)
	}
}

// Over the whole corpus: a change to one node leaves every line before and
// after it the same.
func TestPatchTextOverTheWholeCorpus(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "libs/proto/contracts/pipeline-admission-corpus-v1/*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus: %v", err)
	}
	checked := 0
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		text := string(raw)
		base, err := ParseDoc("flow", "", "chat", text)
		if err != nil || len(base.Nodes) == 0 || CheckPatchable(text) != nil {
			continue
		}
		ids := NodeIDs(base)
		id := ids[len(ids)-1]
		draft, _, issues := ApplyOperations(base, []Operation{{Op: OpUpdateNode, NodeID: id, Set: map[string]any{"zz_marker": 1}}}, nil)
		if len(issues) != 0 {
			continue
		}
		patched, err := PatchText(text, base, draft)
		if IsUnpatchable(err) && strings.Contains(err.Error(), "differ") {
			continue // a repeated node id: the document is refused elsewhere
		}
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(file), err)
			continue
		}
		assertOnlyBlockChanged(t, text, patched, id)
		checked++
	}
	if checked < 15 {
		t.Fatalf("only %d corpus files were patched", checked)
	}
}
