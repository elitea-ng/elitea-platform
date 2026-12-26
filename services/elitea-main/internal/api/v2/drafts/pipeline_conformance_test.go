package drafts_test

// The conformance suite of the pipeline drafts (ADR-0037 amendment 1, A1.6):
// what the other test files of this package do not prove by themselves. The
// map from each of the ten checks to its tests is PIPELINE_DRAFT_CONFORMANCE.md
// in this folder, and TestTheConformanceTableNamesRealTests keeps it honest.

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"

	v2drafts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
)

// A1.6 check 9: a click makes at most two completions, on all four routes,
// however badly the model answers. Both completions of a click carry one
// attribution and the project, so the request log shows them as one click.
func TestEveryPipelineRouteMakesAtMostTwoCompletionsWhenEveryAnswerIsInvalid(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	badOperation := `{"operations":[{"op":"remove_node","node_id":"nope"}]}`
	for _, route := range pipelineRoutes {
		t.Run(route.name, func(t *testing.T) {
			var handler *v2drafts.Handler
			var completer *scripted
			body := route.body
			if strings.HasPrefix(route.name, "edit") {
				store, editBody := editSetup(t, base)
				body = editBody
				completer = &scripted{answers: []string{badOperation, badOperation, badOperation, badOperation, badOperation}}
				handler = buildHandler(completer, allListPermissions, store, nil, nil)
			} else {
				completer = &scripted{answers: []string{brokenDefinition, brokenDefinition, brokenDefinition, brokenDefinition, brokenDefinition}}
				handler = buildHandler(completer, allListPermissions, nil, nil, nil)
			}
			recorder := serveAs(t, route, handler, body)
			if strings.HasSuffix(route.name, "stream") {
				events := frames(recorder.Body.String())
				if len(events) == 0 || events[len(events)-1] != v2drafts.EventDraftError {
					t.Fatalf("events = %v body=%s", events, recorder.Body.String())
				}
			} else if recorder.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
			}
			if len(completer.requests) != 2 {
				t.Fatalf("completions = %d, want the draft and exactly one repair", len(completer.requests))
			}
			first, second := completer.requests[0], completer.requests[1]
			if first.AttributionID == "" || first.AttributionID != second.AttributionID || first.ProjectID != "7" || second.ProjectID != "7" {
				t.Errorf("the two completions are not one click of one project: %+v / %+v", first, second)
			}
			if strings.Contains(recorder.Body.String(), `"instructions"`) || strings.Contains(recorder.Body.String(), v2drafts.EventDraftComplete) {
				t.Error("a draft was kept after two invalid answers")
			}
		})
	}
}

// Two clicks are two attributions: the request log counts a click, not a project.
func TestTwoClicksAreTwoAttributions(t *testing.T) {
	completer := &scripted{answers: []string{echoDefinition, echoDefinition}}
	handler := buildHandler(completer, allListPermissions, nil, nil, nil)
	serveAs(t, buildRoute, handler, buildRoute.body)
	serveAs(t, buildRoute, handler, buildRoute.body)
	if len(completer.requests) != 2 || completer.requests[0].AttributionID == completer.requests[1].AttributionID {
		t.Fatalf("attributions = %+v", completer.requests)
	}
}

// A1.6 check 8: no route writes through the reader of the saved version. A
// draft reads the version once and answers; the store has no write to call.
func TestAnEditReadsTheSavedVersionOnceAndTheReaderCannotWrite(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	good := `{"operations":[{"op":"update_node","node_id":"polish","set":{"input_mapping":{"task":{"type":"fstring","value":"Shorten: {summary}"}}}}]}`
	for _, route := range []pipelineRoute{editRoute, editStream} {
		store.reads = 0
		recorder := serveAs(t, route, buildHandler(&scripted{answers: []string{good}}, allListPermissions, store, nil, nil), body)
		if recorder.Code != http.StatusOK || store.reads != 1 {
			t.Fatalf("%s: status = %d reads = %d", route.name, recorder.Code, store.reads)
		}
	}
	if store.version.Instructions != base {
		t.Error("the saved version changed")
	}
}

// The table of PIPELINE_DRAFT_CONFORMANCE.md names a test for each of the ten
// checks. A name that no longer exists, or a path that moved, fails here.
func TestTheConformanceTableNamesRealTests(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	dir := filepath.Dir(file)
	root := filepath.Join(dir, "../../../../../..")
	table, err := os.ReadFile(filepath.Join(dir, "PIPELINE_DRAFT_CONFORMANCE.md"))
	if err != nil {
		t.Fatal(err)
	}
	var corpus strings.Builder
	for _, folder := range []string{dir, filepath.Join(dir, "../../../domain/pipelinedraft")} {
		entries, err := os.ReadDir(folder)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), "_test.go") {
				raw, err := os.ReadFile(filepath.Join(folder, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				corpus.Write(raw)
			}
		}
	}
	rust, err := os.ReadFile(filepath.Join(root, "services/elitea-worker-rust/src/agents/graph/pipeline_admission_corpus_tests.rs"))
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]bool{}
	for _, line := range strings.Split(string(table), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 4 || !regexp.MustCompile(`^\s*\d+\s*$`).MatchString(cells[1]) {
			continue
		}
		checks[strings.TrimSpace(cells[1])] = true
		for _, ref := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(line, -1) {
			name := ref[1]
			switch {
			case strings.Contains(name, "/"):
				if _, err := os.Stat(filepath.Join(root, name)); err != nil {
					t.Errorf("check %s: the file %s does not exist", strings.TrimSpace(cells[1]), name)
				}
			case strings.HasPrefix(name, "Test"):
				if !strings.Contains(corpus.String(), "func "+name+"(") {
					t.Errorf("check %s: there is no Go test %s", strings.TrimSpace(cells[1]), name)
				}
			case strings.HasPrefix(name, "rust:"):
				if !strings.Contains(string(rust), "fn "+strings.TrimPrefix(name, "rust:")+"(") {
					t.Errorf("check %s: there is no Rust test %s", strings.TrimSpace(cells[1]), name)
				}
			}
		}
	}
	for n := 1; n <= 10; n++ {
		if !checks[strconv.Itoa(n)] {
			t.Errorf("the table has no row for check %d", n)
		}
	}
}

// The mock model of the browser journey (deploy/mock-llm) answers a Build with
// AI click with a fixed pipeline. This reads that answer from the mock's source
// and runs it through the real Build route, so the journey cannot go stale
// against the validator: a rule change that refuses the answer fails here first.
func TestTheMockModelsPipelineDraftReplyIsAValidDraft(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	source, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../../../../deploy/mock-llm/server.py"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?s)PIPELINE_DRAFT_REPLY = r'\'\'(.*?)\'\'\'`).FindSubmatch(source)
	if match == nil {
		t.Fatal("the mock model has no PIPELINE_DRAFT_REPLY")
	}
	// The stack of the browser journey has no code sandbox, so the answer must be
	// valid without one.
	internaltools.SetSandboxAvailable(false)
	t.Cleanup(func() { internaltools.SetSandboxAvailable(true) })
	completer := &scripted{answers: []string{string(match[1])}}
	recorder := serveAs(t, buildRoute, secretHandler(completer, "autotest_draft_secret"), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	draft := strictDraft(t, recorder)
	if len(completer.requests) != 1 || len(draft.Reach) != 1 || draft.Reach[0].NodeId != "autotest_draft_probe" || draft.Reach[0].Id != "secret:autotest_draft_probe:autotest_draft_secret" || !strings.Contains(draft.Instructions, "id: autotest_draft_probe") {
		t.Fatalf("completions = %d draft = %+v", len(completer.requests), draft)
	}
}
