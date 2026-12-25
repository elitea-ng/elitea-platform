package chathistory_test

// The two write paths of a provider chat transcript, and the rules that decide
// whether a turn is recorded at all.
//
// Both are exercised through History rather than through a mounted route,
// because what is under test is the DECISION — is this a turn, whose is it,
// did the provider accept it, is this poll terminal. The DeepWiki and
// Inventory route tests prove the wrapper is mounted.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/chathistory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/proxy"
)

// recordingStore is a providerchat.Store that remembers what it was asked to
// write, and enforces the same idempotency rule the real one does — the
// answer of an invocation that already has one is not written twice. Without
// that rule here, a tee that recorded every poll would pass.
type recordingStore struct {
	mutex     sync.Mutex
	questions []providerchat.Question
	answers   []providerchat.Answer
	answered  map[string]bool
	questErr  error
	answerErr error
}

func newRecordingStore() *recordingStore {
	return &recordingStore{answered: map[string]bool{}}
}

func (s *recordingStore) RecordQuestion(_ context.Context, question providerchat.Question) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.questErr != nil {
		return s.questErr
	}
	s.questions = append(s.questions, question)
	return nil
}

func (s *recordingStore) RecordAnswer(_ context.Context, answer providerchat.Answer) (bool, error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.answerErr != nil {
		return false, s.answerErr
	}
	if s.answered[answer.InvocationID] {
		return false, nil
	}
	s.answered[answer.InvocationID] = true
	s.answers = append(s.answers, answer)
	return true, nil
}

func (s *recordingStore) recorded() ([]providerchat.Question, []providerchat.Answer) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]providerchat.Question(nil), s.questions...), append([]providerchat.Answer(nil), s.answers...)
}

const (
	ChatKeyHeader = "X-Test-Chat"
	ToolkitHeader = "X-Test-Toolkit"
)

// wikiSpec is shaped like DeepWiki's: every tool, a capability per tool.
var wikiSpec = chathistory.Spec{
	Source: providerchat.DeepWikiSource, ChatHeader: ChatKeyHeader, ToolkitHeader: ToolkitHeader,
	Capability: func(tool string) string {
		if tool == "deep_research" {
			return "research"
		}
		return "ask"
	},
}

// inventorySpec is shaped like Inventory's: one chat tool, the toolkit in the
// body, an answer document.
var inventorySpec = chathistory.Spec{
	Source: providerchat.InventorySource, ChatHeader: ChatKeyHeader, ToolkitHeader: ToolkitHeader,
	Tools: []string{"inventory_search/investigate"}, ToolkitInBody: true,
	AnswerFields: []string{"citations", "tokens_in", "tokens_out"},
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func quietHistory(store providerchat.Store) *chathistory.History {
	return chathistory.New(wikiSpec, store, quiet())
}

// serveInvoke drives one invoke through WrapInvoke, standing in for
// material.Invocation.Serve: it reports what the handler saw and then calls
// the observer the request carries exactly where Serve does — after the hop,
// with the client's own body and the provider's answer.
func serveInvoke(
	history *chathistory.History, request *http.Request, served material.Served,
) (seenHeaders http.Header) {
	handler := history.WrapInvoke(func(_ http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		if observer := material.ObserverFrom(r.Context()); observer != nil {
			observer(r.Context(), served)
		}
	})
	handler(httptest.NewRecorder(), request)
	return seenHeaders
}

func invokeRequestFor(toolkitName, toolName, chatKey, toolkit, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/x/tools/7/"+toolkitName+"/"+toolName+"/invoke", strings.NewReader(body))
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("toolkit_name", toolkitName)
	routeContext.URLParams.Add("tool_name", toolName)
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	if chatKey != "" {
		request.Header.Set(ChatKeyHeader, chatKey)
	}
	if toolkit != "" {
		request.Header.Set(ToolkitHeader, toolkit)
	}
	return request
}

func invokeRequest(chatKey, toolkit, body string) *http.Request {
	return invokeRequestFor("Wikis", "ask", chatKey, toolkit, body)
}

const askBody = `{"configuration":{"parameters":{}},"parameters":{"question":"Where do the pages live?"}}`

func TestObserveRecordsTheQuestionOfAnAcceptedInvoke(t *testing.T) {
	store := newRecordingStore()
	history := quietHistory(store)

	serveInvoke(history, invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolkitName: "Wikis", ToolName: "ask",
		Request:  []byte(askBody),
		Response: []byte(`{"invocation_id":"inv-1","status":"Started"}`),
		Status:   http.StatusOK,
	})

	questions, _ := store.recorded()
	if len(questions) != 1 {
		t.Fatalf("recorded %d questions, want 1", len(questions))
	}
	got := questions[0]
	if got.InvocationID != "inv-1" {
		t.Errorf("invocation = %q, want inv-1", got.InvocationID)
	}
	if got.Question != "Where do the pages live?" {
		t.Errorf("question = %q", got.Question)
	}
	if got.ChatKey != "chat-1" || got.ToolkitID != objectids.ToolkitIDFromTestNumber(42) {
		t.Errorf("conversation = %q toolkit = %v, want chat-1 and 42", got.ChatKey, got.ToolkitID)
	}
	if got.ProjectID != objectids.ProjectIDFromTestNumber(7) || got.UserID != objectids.UserIDFromTestNumber(3) {
		t.Errorf("project = %v user = %s, want 7 and 3", got.ProjectID, got.UserID)
	}
	if got.Capability != "ask" {
		t.Errorf("capability = %q, want ask", got.Capability)
	}
}

// The tool decides the label, not the drawer's toggle: the toggle can move
// while a question is in flight.
func TestObserveLabelsResearchByItsTool(t *testing.T) {
	store := newRecordingStore()
	serveInvoke(quietHistory(store), invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolkitName: "Wikis", ToolName: "deep_research",
		Request:  []byte(askBody),
		Response: []byte(`{"invocation_id":"inv-9"}`),
		Status:   http.StatusOK,
	})
	questions, _ := store.recorded()
	if len(questions) != 1 || questions[0].Capability != "research" {
		t.Fatalf("capability = %+v, want one question labelled research", questions)
	}
}

// The headers are the platform's bookkeeping. A provider that received them
// would be handed a conversation id it has no idea what to do with.
func TestWrapInvokeStripsTheDrawersHeadersBeforeTheHop(t *testing.T) {
	seen := serveInvoke(quietHistory(newRecordingStore()),
		invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody), material.Served{Status: http.StatusOK})
	if value := seen.Get(ChatKeyHeader); value != "" {
		t.Errorf("%s survived the wrapper as %q", ChatKeyHeader, value)
	}
	if value := seen.Get(ToolkitHeader); value != "" {
		t.Errorf("%s survived the wrapper as %q", ToolkitHeader, value)
	}
}

// A generation is an invoke on the same route and carries no conversation.
// Recording one would put a wiki build into somebody's chat drawer.
func TestObserveRecordsNothingWithoutAConversationKey(t *testing.T) {
	store := newRecordingStore()
	serveInvoke(quietHistory(store), invokeRequest("", "00000000-0000-0000-0000-000000000042", askBody), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask",
		Request:  []byte(askBody),
		Response: []byte(`{"invocation_id":"inv-1"}`),
		Status:   http.StatusOK,
	})
	if questions, _ := store.recorded(); len(questions) != 0 {
		t.Fatalf("recorded %d questions for a request with no conversation key", len(questions))
	}
}

func TestObserveRecordsNothingForARefusedOrUnfollowableInvoke(t *testing.T) {
	for name, served := range map[string]material.Served{
		"refused by the provider": {
			ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask", Request: []byte(askBody),
			Response: []byte(`{"error":"nope"}`), Status: http.StatusBadRequest,
		},
		"accepted with no invocation id": {
			ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask", Request: []byte(askBody),
			Response: []byte(`{"status":"Started"}`), Status: http.StatusOK,
		},
		"a body carrying no question": {
			ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask", Request: []byte(`{"parameters":{}}`),
			Response: []byte(`{"invocation_id":"inv-1"}`), Status: http.StatusOK,
		},
		"a body too large to capture": {
			ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask", Request: nil,
			Response: []byte(`{"invocation_id":"inv-1"}`), Status: http.StatusOK,
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := newRecordingStore()
			serveInvoke(quietHistory(store), invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody), served)
			if questions, _ := store.recorded(); len(questions) != 0 {
				t.Fatalf("recorded %d questions, want none", len(questions))
			}
		})
	}
}

// A nil History must not switch body capture on, and must still serve.
func TestANilHistoryObservesNothingAndStillServes(t *testing.T) {
	if chathistory.New(wikiSpec, nil, nil) != nil {
		t.Fatal("New built a recorder with no store")
	}
	var history *chathistory.History
	served := false
	history.WrapInvoke(func(_ http.ResponseWriter, r *http.Request) {
		served = true
		if material.ObserverFrom(r.Context()) != nil {
			t.Error("a facade that records nothing asked for body capture")
		}
	})(httptest.NewRecorder(), invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody))
	if !served {
		t.Fatal("a nil History did not serve the invoke")
	}
}

// pollThrough drives one poll through the tee. `inner` stands in for the hop:
// it fills the Outcome the way providerhost/proxy's Forward does and
// writes the same bytes to the caller.
func pollThrough(history *chathistory.History, status int, body string) *httptest.ResponseRecorder {
	return pollThroughFor(history, "Wikis", "ask", status, body)
}

func pollThroughFor(
	history *chathistory.History, toolkitName, toolName string, status int, body string,
) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/api/v2/x/invocations/00000000-0000-0000-0000-000000000007/"+toolkitName+"/"+toolName+"/inv-1", nil)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("toolkit_name", toolkitName)
	routeContext.URLParams.Add("tool_name", toolName)
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	// The stand-in hop reports through the Outcome exactly as
	// providerhost/proxy's Forward does, and writes the same bytes to
	// the caller — so a tee that quietly consumed the body would be visible
	// in the recorder rather than only in the store.
	forward := history.Poll(func(
		w http.ResponseWriter, r *http.Request, _, _, _ string,
	) {
		if outcome := proxy.OutcomeFrom(r.Context()); outcome != nil {
			outcome.Status = status
			if outcome.CaptureLimit > 0 {
				outcome.Body = []byte(body)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	forward(recorder, request, "/tools/Wikis/ask/invocations/inv-1", objectids.ProjectIDFromTestNumber(7).String(), "00000000-0000-0000-0000-000000000003")
	return recorder
}

func TestPollRecordsTheAnswerOfATerminalPoll(t *testing.T) {
	store := newRecordingStore()
	history := quietHistory(store)

	recorder := pollThrough(history, http.StatusOK,
		`{"invocation_id":"inv-1","status":"Completed","result":"[{\"object_type\":\"message\",\"data\":\"The pages live in wiki_pages/.\"}]"}`)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the tee changed the caller's status to %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "wiki_pages") {
		t.Fatalf("the tee changed the caller's body: %s", recorder.Body.String())
	}
	_, answers := store.recorded()
	if len(answers) != 1 {
		t.Fatalf("recorded %d answers, want 1", len(answers))
	}
	if answers[0].Content != "The pages live in wiki_pages/." {
		t.Errorf("answer = %q", answers[0].Content)
	}
	if answers[0].IsError {
		t.Error("a completed answer was recorded as an error")
	}
	if answers[0].ProjectID != objectids.ProjectIDFromTestNumber(7) || answers[0].UserID != objectids.UserIDFromTestNumber(3) {
		t.Errorf("project = %v user = %s, want 7 and 3", answers[0].ProjectID, answers[0].UserID)
	}
}

// THE IDEMPOTENCY THE FEATURE TURNS ON. The browser polls on an interval and
// nothing stops it reaching the terminal payload again — a refocus, a second
// tab, a slow render. A second write would show the answer twice.
func TestPollWritesTheAnswerOnceUnderRepeatedPolls(t *testing.T) {
	store := newRecordingStore()
	history := quietHistory(store)
	terminal := `{"invocation_id":"inv-1","status":"Completed","result":"done"}`

	for range 5 {
		pollThrough(history, http.StatusOK, terminal)
	}

	if _, answers := store.recorded(); len(answers) != 1 {
		t.Fatalf("five terminal polls recorded %d answers, want 1", len(answers))
	}
}

func TestPollWritesTheAnswerOnceUnderConcurrentPolls(t *testing.T) {
	store := newRecordingStore()
	history := quietHistory(store)
	terminal := `{"invocation_id":"inv-1","status":"Completed","result":"done"}`

	var waiting sync.WaitGroup
	for range 16 {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			pollThrough(history, http.StatusOK, terminal)
		}()
	}
	waiting.Wait()

	if _, answers := store.recorded(); len(answers) != 1 {
		t.Fatalf("sixteen concurrent terminal polls recorded %d answers, want 1", len(answers))
	}
}

func TestPollRecordsNothingBeforeTheInvocationEnds(t *testing.T) {
	for name, body := range map[string]string{
		"started":                 `{"invocation_id":"inv-1","status":"Started"}`,
		"in progress":             `{"invocation_id":"inv-1","status":"InProgress"}`,
		"a status we do not know": `{"invocation_id":"inv-1","status":"Reticulating"}`,
		"no status at all":        `{"invocation_id":"inv-1"}`,
		"no invocation id":        `{"status":"Completed","result":"done"}`,
		"not json":                `<html>gateway</html>`,
	} {
		t.Run(name, func(t *testing.T) {
			store := newRecordingStore()
			pollThrough(quietHistory(store), http.StatusOK, body)
			if _, answers := store.recorded(); len(answers) != 0 {
				t.Fatalf("recorded %d answers for %s", len(answers), name)
			}
		})
	}
}

// A failed run is a turn too. Dropping it would make a conversation whose
// answer failed indistinguishable from one whose answer was never drained —
// the accepted gap this feature ships with.
func TestPollRecordsAFailedRunAsAnErrorTurn(t *testing.T) {
	store := newRecordingStore()
	pollThrough(quietHistory(store), http.StatusOK,
		`{"invocation_id":"inv-1","status":"Error","result":"the repository could not be cloned"}`)

	_, answers := store.recorded()
	if len(answers) != 1 || !answers[0].IsError {
		t.Fatalf("answers = %+v, want one error turn", answers)
	}
	if answers[0].Content != "the repository could not be cloned" {
		t.Errorf("answer = %q", answers[0].Content)
	}
}

func TestPollRecordsNothingWhenTheHopItselfFailed(t *testing.T) {
	store := newRecordingStore()
	pollThrough(quietHistory(store), http.StatusBadGateway,
		`{"invocation_id":"inv-1","status":"Completed","result":"done"}`)
	if _, answers := store.recorded(); len(answers) != 0 {
		t.Fatalf("recorded %d answers for a 502", len(answers))
	}
}

// A transcript that cannot be written must not cost the user their answer.
// The invocation is already running by the time the question is recorded, and
// the answer has already been written to the browser by the time the tee
// runs, so both failures are logged and swallowed.
func TestARecordingFailureDoesNotChangeWhatTheCallerReceives(t *testing.T) {
	store := newRecordingStore()
	store.questErr = errors.New("the database is down")
	store.answerErr = errors.New("the database is still down")
	history := quietHistory(store)

	serveInvoke(history, invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", askBody), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolName: "ask",
		Request: []byte(askBody), Response: []byte(`{"invocation_id":"inv-1"}`),
		Status: http.StatusOK,
	})
	recorder := pollThrough(history, http.StatusOK,
		`{"invocation_id":"inv-1","status":"Completed","result":"done"}`)

	if recorder.Code != http.StatusOK || recorder.Body.String() == "" {
		t.Fatalf("a failed recording changed the response: %d %q", recorder.Code, recorder.Body.String())
	}
}

// ---- An Inventory-shaped chat (issue 3973) ---------------------------------

const investigateBody = `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000042","parameters":{}},` +
	`"parameters":{"question":"Which services call billing?","llm_model":"gpt-5","output_format":"json"}}`

func investigate(history *chathistory.History, toolkitName, toolName, toolkit, body string) http.Header {
	return serveInvoke(history, invokeRequestFor(toolkitName, toolName, "ask-1", toolkit, body), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolkitName: toolkitName, ToolName: toolName,
		Request:  []byte(body),
		Response: []byte(`{"invocation_id":"inv-7","status":"Started"}`),
		Status:   http.StatusOK,
	})
}

func TestAnInventoryQuestionIsRecordedUnderItsSourceWithItsModel(t *testing.T) {
	store := newRecordingStore()
	seen := investigate(chathistory.New(inventorySpec, store, quiet()),
		"inventory_search", "investigate", "00000000-0000-0000-0000-000000000042", investigateBody)

	questions, _ := store.recorded()
	if len(questions) != 1 {
		t.Fatalf("recorded %d questions, want 1", len(questions))
	}
	got := questions[0]
	if got.Source != providerchat.InventorySource || got.ToolkitID != objectids.ToolkitIDFromTestNumber(42) || got.ChatKey != "ask-1" {
		t.Errorf("question = %+v, want source inventory, toolkit 42, key ask-1", got)
	}
	if got.Question != "Which services call billing?" || got.Model != "gpt-5" {
		t.Errorf("question = %q model = %q", got.Question, got.Model)
	}
	if got.Capability != "" {
		t.Errorf("capability = %q, want none for a one-agent chat", got.Capability)
	}
	if seen.Get(ChatKeyHeader) != "" || seen.Get(ToolkitHeader) != "" {
		t.Errorf("the chat headers reached the hop: %v", seen)
	}
}

// Only investigate is a chat. Every other tool on the route — an ingestion, a
// read — is forwarded with the headers STRIPPED and nothing recorded.
func TestAToolThatIsNotAChatIgnoresTheHeadersButStillStripsThem(t *testing.T) {
	for _, pair := range [][2]string{{"inventory", "run_ingestion"}, {"inventory", "investigate"}, {"inventory_search", "search_graph"}} {
		t.Run(pair[0]+"/"+pair[1], func(t *testing.T) {
			store := newRecordingStore()
			seen := investigate(chathistory.New(inventorySpec, store, quiet()), pair[0], pair[1], "00000000-0000-0000-0000-000000000042", investigateBody)
			if questions, _ := store.recorded(); len(questions) != 0 {
				t.Fatalf("recorded %d questions for %s/%s", len(questions), pair[0], pair[1])
			}
			if seen.Get(ChatKeyHeader) != "" || seen.Get(ToolkitHeader) != "" {
				t.Errorf("the chat headers reached the hop: %v", seen)
			}
		})
	}
}

// The header cannot file a question about one toolkit under another's
// session list: the body names the toolkit the facade actually invoked.
func TestAToolkitHeaderThatIsNotTheInvokedToolkitIsNotRecorded(t *testing.T) {
	store := newRecordingStore()
	investigate(chathistory.New(inventorySpec, store, quiet()),
		"inventory_search", "investigate", "00000000-0000-0000-0000-000000000099", investigateBody)
	if questions, _ := store.recorded(); len(questions) != 0 {
		t.Fatalf("recorded %d questions under a toolkit the request did not invoke", len(questions))
	}
}

func inventoryPoll(store *recordingStore, document string) {
	result := `[{"object_type":"message","result_target":"response","data":` + quoteJSON(document) + `}]`
	pollThroughFor(chathistory.New(inventorySpec, store, quiet()), "inventory_search", "investigate", http.StatusOK,
		`{"invocation_id":"inv-7","status":"Completed","result":`+quoteJSON(result)+`}`)
}

func quoteJSON(text string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + replacer.Replace(text) + `"`
}

// The answer is the document's `answer`, and what renders the chips and the
// footer on a resumed session is kept beside it — and nothing else is.
func TestAnInventoryAnswerKeepsItsTextAndItsMetadata(t *testing.T) {
	store := newRecordingStore()
	inventoryPoll(store, `{"answer":"Two services do.","citations":[{"entity_id":"e1"}],`+
		`"tool_calls":[{"tool":"search_graph"}],"tokens_in":120,"tokens_out":30}`)

	_, answers := store.recorded()
	if len(answers) != 1 {
		t.Fatalf("recorded %d answers, want 1", len(answers))
	}
	got := answers[0]
	if got.Source != providerchat.InventorySource || got.Content != "Two services do." || got.IsError {
		t.Fatalf("answer = %+v", got)
	}
	if _, ok := got.Result["citations"]; !ok || got.Result["tokens_in"] != float64(120) || got.Result["tokens_out"] != float64(30) {
		t.Errorf("result = %v, want citations and token counts", got.Result)
	}
	if _, ok := got.Result["tool_calls"]; ok {
		t.Errorf("result kept a field the spec does not name: %v", got.Result)
	}
}

func TestAnInventoryAnswerWithNoAnswerIsAnErrorTurn(t *testing.T) {
	for name, document := range map[string]string{
		"the engine's error":         `{"answer":"","error":"the model refused"}`,
		"nothing at all":             `{"answer":""}`,
		"an error and no answer key": `{"error":"model unavailable","tokens_in":0}`,
		"a null answer":              `{"answer":null,"tokens_in":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			store := newRecordingStore()
			inventoryPoll(store, document)
			_, answers := store.recorded()
			if len(answers) != 1 || !answers[0].IsError || answers[0].Content == "" {
				t.Fatalf("answers = %+v, want one error turn with text", answers)
			}
		})
	}
}

// Prose is still an answer: a provider that did not answer a document keeps
// its text, with nothing beside it.
func TestAnInventoryAnswerThatIsNotADocumentIsKeptAsText(t *testing.T) {
	store := newRecordingStore()
	inventoryPoll(store, "Plain words.")
	_, answers := store.recorded()
	if len(answers) != 1 || answers[0].Content != "Plain words." || answers[0].Result != nil {
		t.Fatalf("answers = %+v", answers)
	}
}

// A poll of a tool that is not a chat never reaches the store: it can match
// no question, and each would cost a transaction.
func TestAPollOfAToolThatIsNotAChatIsNotTeed(t *testing.T) {
	store := newRecordingStore()
	store.answerErr = errors.New("the store must not be asked")
	recorder := pollThroughFor(chathistory.New(inventorySpec, store, quiet()), "inventory", "run_ingestion",
		http.StatusOK, `{"invocation_id":"inv-1","status":"Completed","result":"done"}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "done") {
		t.Fatalf("the poll was changed: %d %s", recorder.Code, recorder.Body.String())
	}
	if _, answers := store.recorded(); len(answers) != 0 {
		t.Fatalf("recorded %d answers for an ingestion poll", len(answers))
	}
}

// One mistyped field must not cost the turn its question.
func TestAMistypedFieldDoesNotLoseTheQuestion(t *testing.T) {
	store := newRecordingStore()
	body := `{"configuration":{"application_id":"seven"},"parameters":{"question":"Still here?","llm_model":{"x":1}}}`
	serveInvoke(quietHistory(store), invokeRequest("chat-1", "00000000-0000-0000-0000-000000000042", body), material.Served{
		ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), ToolkitName: "Wikis", ToolName: "ask",
		Request: []byte(body), Response: []byte(`{"invocation_id":"inv-1"}`), Status: http.StatusOK,
	})
	questions, _ := store.recorded()
	if len(questions) != 1 || questions[0].Question != "Still here?" || questions[0].Model != "" {
		t.Fatalf("questions = %+v, want the question with no model", questions)
	}
}
