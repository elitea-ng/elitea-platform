package eliteacore

import (
	"reflect"
	"testing"
)

// ADR-0073, story 4812: Keep ready travels in an agent file. The tests below
// are the apply side (the file is read into the wishes and the version meta),
// the diff side (the document of a link counts the switch, and counts it only
// when it is on), and an older file that knows nothing of it.

const keepReadyFile = `---
name: A
internal_tools: [planner, attachments]
keep_ready_modules: [planner]
toolkits:
  - toolkit: github
    type: github
    tools: [get_issue]
    keep_ready: true
  - toolkit: jira
    type: jira
    tools: [search]
---
`

const olderFile = `---
name: A
internal_tools: [planner]
toolkits:
  - toolkit: github
    type: github
    tools: [get_issue]
---
`

func entryOf(t *testing.T, text string) agentEntry {
	t.Helper()
	file, failure := parseAgentFile([]byte(text))
	if failure != nil {
		t.Fatal(failure)
	}
	return buildAgentEntry(file)
}

func TestAnAgentFileReadsKeepReadyOfEachToolkitAndOfTheModules(t *testing.T) {
	built := entryOf(t, keepReadyFile)
	if len(built.wishes) != 2 || !built.wishes[0].keepReady || built.wishes[1].keepReady {
		t.Fatalf("wishes = %+v", built.wishes)
	}
	meta, _ := built.version["meta"].(map[string]any)
	if got := meta["keep_ready_modules"]; !reflect.DeepEqual(got, []any{"planner"}) {
		t.Fatalf("meta keep_ready_modules = %v", got)
	}
}

func TestAnOlderAgentFileKeepsNothingReady(t *testing.T) {
	built := entryOf(t, olderFile)
	for _, wish := range built.wishes {
		if wish.keepReady {
			t.Fatalf("%s is kept ready by a file that does not say so", wish.name)
		}
	}
	meta, _ := built.version["meta"].(map[string]any)
	if _, present := meta["keep_ready_modules"]; present {
		t.Fatalf("an older file invented keep_ready_modules: %v", meta)
	}
}

func TestADiffSeesAToolkitSwitchedToKeepReady(t *testing.T) {
	off := []toolLink{{name: "github", kind: "github", selected: []any{"get_issue"}}}
	on := []toolLink{{name: "github", kind: "github", selected: []any{"get_issue"}, keepReady: true}}
	if reflect.DeepEqual(linkDocuments(off, nil), linkDocuments(on, nil)) {
		t.Fatal("the diff does not see Keep ready")
	}
	// A link that was never kept ready has the document an earlier apply recorded.
	for _, document := range linkDocuments(off, nil) {
		if _, present := document.(map[string]any)["keep_ready"]; present {
			t.Fatalf("an off link names keep_ready: %v", document)
		}
	}
	created := []toolkitWish{{name: "github", kind: "github", keepReady: true}}
	documents := linkDocuments(nil, created)
	if documents[0].(map[string]any)["keep_ready"] != true {
		t.Fatalf("a created link lost keep_ready: %v", documents)
	}
}

func TestTwoBlocksThatDifferOnlyInKeepReadyAreNotTheSameToolkit(t *testing.T) {
	left := toolkitWish{name: "github", kind: "github"}
	right := left
	right.keepReady = true
	if sameToolkitWish(left, right) {
		t.Fatal("a switched Keep ready reads as no change, so an apply would skip it")
	}
	if !sameToolkitWish(right, right) {
		t.Fatal("equal blocks differ")
	}
}

// An import of an export that was made before the setting (no key), or of a
// file whose value is not a boolean, makes links that keep nothing ready.
func TestAnImportOfAnOlderExportKeepsNothingReady(t *testing.T) {
	for name, block := range map[string]map[string]any{
		"no key":       {"name": "github"},
		"null":         {"keep_ready": nil},
		"text":         {"keep_ready": "true"},
		"number":       {"keep_ready": 1},
		"false":        {"keep_ready": false},
		"empty object": {},
	} {
		if importedKeepReady(block) {
			t.Errorf("%s reads as kept ready", name)
		}
	}
	if !importedKeepReady(map[string]any{"keep_ready": true}) {
		t.Error("a link exported as kept ready is imported as off")
	}
}
