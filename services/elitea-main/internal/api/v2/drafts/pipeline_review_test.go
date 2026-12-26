package drafts_test

// Tests of the review round of the pipeline draft routes: what the reach list
// covers, the secrets a draft may name, the text an Edit writes, and the bounds
// of one click. Each behaviour has a test that fails without it.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2drafts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

var secretPermissions = listPermissions{held: []string{"models.applications.tools.list", "models.applications.applications.list", "configuration.secrets.secret.list"}}

// secretNames is the secret reader of a test: the names the caller may read.
type secretNames struct {
	names []string
	err   error
	calls int
}

func (s *secretNames) ReadableSecretNames(*http.Request, string) ([]string, error) {
	s.calls++
	return s.names, s.err
}

func handlerWith(completer *scripted, perms listPermissionsResolver, versions v2drafts.VersionReader, rows []map[string]any, apps []applications.Application, extra ...v2drafts.Option) *v2drafts.Handler {
	options := []v2drafts.Option{
		v2drafts.WithPermissions(perms),
		v2drafts.WithToolkitsRepo(fakeToolkitsReader{rows: rows}),
		v2drafts.WithAppsRepo(fakeAppsReader{rows: apps}),
	}
	if versions != nil {
		options = append(options, v2drafts.WithApplicationVersions(versions))
	}
	return v2drafts.NewHandler(completer, append(options, extra...)...)
}

// secretHandler is a Build handler whose caller may read the named secrets.
func secretHandler(completer *scripted, names ...string) *v2drafts.Handler {
	return handlerWith(completer, secretPermissions, nil, nil, nil, v2drafts.WithSecretNames(&secretNames{names: names}))
}

// draftView is the part of a draft body these tests read.
type draftView struct {
	Instructions string `json:"instructions"`
	Reach        []struct {
		Kind   string `json:"kind"`
		Change string `json:"change"`
		NodeID string `json:"node_id"`
		Detail string `json:"detail"`
	} `json:"reach"`
	Warnings []struct {
		Code string `json:"code"`
	} `json:"warnings"`
	Diff struct {
		StateChanged     []string `json:"state_changed"`
		AttachmentsAdded []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"attachments_added"`
	} `json:"diff"`
}

func reachKinds(view draftView) []string {
	var kinds []string
	for _, item := range view.Reach {
		kinds = append(kinds, item.Kind+":"+item.NodeID)
	}
	return kinds
}

func issueCodes(body issuesBody) []string {
	var codes []string
	for _, issue := range body.Issues {
		codes = append(codes, issue.Code)
	}
	return codes
}

func hasIssue(body issuesBody, code, field string) bool {
	for _, issue := range body.Issues {
		if issue.Code == code && (field == "" || issue.Field == field) {
			return true
		}
	}
	return false
}

// ---- 1: the toolkits an llm node attaches through tool_names ---------------

const attachJira = `{"operations":[{"op":"update_node","node_id":"draft","set":{"tool_names":{"jira":["search","create"]}}}]}`

func TestAToolNamesToolkitIsInTheReachAndTheDiff(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	rows := []map[string]any{{"id": "1", "name": "jira", "toolkit_name": "jira", "type": "custom"}}
	completer := &scripted{answers: []string{attachJira}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, rows, nil), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	strictDraft(t, recorder)
	view := decode[draftView](t, recorder)
	if len(view.Reach) != 1 || view.Reach[0].Kind != "toolkit" || view.Reach[0].NodeID != "draft" ||
		!strings.Contains(view.Reach[0].Detail, "jira") || !strings.Contains(view.Reach[0].Detail, "create, search") {
		t.Fatalf("reach = %+v", view.Reach)
	}
	if len(view.Diff.AttachmentsAdded) != 1 || view.Diff.AttachmentsAdded[0].Kind != "toolkit" || view.Diff.AttachmentsAdded[0].Name != "jira" {
		t.Fatalf("attachments = %+v", view.Diff.AttachmentsAdded)
	}
}

func TestAToolNamesToolkitTheCallerCannotSeeIsNotFound(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	completer := &scripted{answers: []string{attachJira, attachJira}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	got := decode[issuesBody](t, recorder)
	if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(got, "R_TOOLKIT_NOT_FOUND", "tool_names") {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

// ---- 2: {{secret.NAME}} references -----------------------------------------

func secretAnswer(name string) string {
	return strings.Replace(echoDefinition, "Repeat the text.", "Token {{secret."+name+"}}", 1)
}

func TestASecretTheCallerCanReadIsListedInTheReachAndOfferedToTheModel(t *testing.T) {
	completer := &scripted{answers: []string{secretAnswer("api_token")}}
	recorder := serveAs(t, buildRoute, secretHandler(completer, "api_token", "other_one"), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	strictDraft(t, recorder)
	view := decode[draftView](t, recorder)
	if len(view.Reach) != 1 || view.Reach[0].Kind != "secret" || !strings.Contains(view.Reach[0].Detail, "api_token") {
		t.Fatalf("reach = %+v", view.Reach)
	}
	system, user := completer.requests[0].Messages[0].Content, completer.requests[0].Messages[1].Content
	if !strings.Contains(user, "===== BEGIN PROJECT SECRETS =====") || !strings.Contains(user, "other_one") {
		t.Fatalf("the secret list is not a data section:\n%s", user)
	}
	if strings.Contains(system, "Do not write {{secret") || !strings.Contains(system, "{{secret.NAME}}") {
		t.Fatal("the prompt does not tell the model how to refer to a secret")
	}
}

func TestAnUnknownAndAnUnreadableSecretGetOneAnswer(t *testing.T) {
	unknown := &scripted{answers: []string{secretAnswer("vault_key"), secretAnswer("vault_key")}}
	recorderUnknown := serveAs(t, buildRoute, secretHandler(unknown, "other"), buildRoute.body)
	// The caller may not list secrets at all: the same name is "not found" too.
	blind := &scripted{answers: []string{secretAnswer("vault_key"), secretAnswer("vault_key")}}
	handler := handlerWith(blind, allListPermissions, nil, nil, nil, v2drafts.WithSecretNames(&secretNames{names: []string{"vault_key"}}))
	recorderBlind := serveAs(t, buildRoute, handler, buildRoute.body)
	var messages []string
	for _, recorder := range []*httptest.ResponseRecorder{recorderUnknown, recorderBlind} {
		got := decode[issuesBody](t, recorder)
		if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(got, "R_SECRET_NOT_FOUND", "") || len(got.Issues) != 1 {
			t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
		}
		messages = append(messages, recorder.Body.String())
	}
	if messages[0] != messages[1] {
		t.Errorf("the two answers differ:\n%s\n%s", messages[0], messages[1])
	}
}

func TestADeploymentWithNoSecretReaderRefusesANewSecretReference(t *testing.T) {
	completer := &scripted{answers: []string{secretAnswer("api_token"), secretAnswer("api_token")}}
	recorder := serveAs(t, buildRoute, buildHandler(completer, secretPermissions, nil, nil, nil), buildRoute.body)
	if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(decode[issuesBody](t, recorder), "R_SECRET_NOT_FOUND", "") {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAFailedSecretListEndsTheClickAsAnErrorWithoutACompletion(t *testing.T) {
	completer := &scripted{answers: []string{secretAnswer("api_token")}}
	handler := handlerWith(completer, secretPermissions, nil, nil, nil, v2drafts.WithSecretNames(&secretNames{err: errors.New("vault down")}))
	recorder := serveAs(t, buildRoute, handler, buildRoute.body)
	if recorder.Code != http.StatusInternalServerError || len(completer.requests) != 0 || strings.Contains(recorder.Body.String(), "vault down") {
		t.Fatalf("status = %d completions = %d body=%s", recorder.Code, len(completer.requests), recorder.Body.String())
	}
}

func TestAnEditNeedsNoCheckForASecretReferenceItDidNotAdd(t *testing.T) {
	definition := strings.Replace(twoNodeDefinition, "Polish: {summary}", "Polish {summary} with {{secret.old_key}}", 1)
	base := canonical(t, definition)
	store, body := editSetup(t, base)
	answer := `{"operations":[{"op":"update_node","node_id":"draft","set":{"input_mapping":{"task":{"type":"fstring","value":"Write: {text}"}}}}]}`
	completer := &scripted{answers: []string{answer}}
	recorder := serveAs(t, editRoute, handlerWith(completer, secretPermissions, store, nil, nil, v2drafts.WithSecretNames(&secretNames{})), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if view := decode[draftView](t, recorder); len(view.Reach) != 0 {
		t.Fatalf("a reference that was there is new: %+v", view.Reach)
	}
}

// ---- 4: an Edit writes into the saved text ---------------------------------

const savedText = `# the support desk
state:
  text:
    type: str
    value: hello
  zip: {type: str, value: 00123}   # keep the zeros
  summary:
    type: str
entry_point: draft
nodes:
# first step
- id: draft
  type: llm
  input: [text]
  input_mapping:
    task: {type: fstring, value: "Draft: {text}"}   # the prompt
  output: [summary]
  transition: polish

- id: polish
  type: llm
  input: [summary]
  input_mapping:
    task: {type: fstring, value: "Polish: {summary}"}
  output: [summary]
  transition: END
# the end
`

// Both paths of an edit write the saved text: a pipeline with no problem, and
// one whose old problem (a string variable with a number as default) stays a
// warning.
func TestEditKeepsEveryLineOutsideTheChangedNodeAsItWas(t *testing.T) {
	clean := strings.Replace(savedText, "zip: {type: str, value: 00123}", "zip: {type: int, value: 00123}", 1)
	for name, saved := range map[string]string{"clean": clean, "old problem": savedText} {
		store, body := editSetup(t, saved)
		answer := `{"operations":[{"op":"update_node","node_id":"polish","set":{"input_mapping":{"task":{"type":"fstring","value":"Shorten: {summary}"}}}}]}`
		completer := &scripted{answers: []string{answer}}
		recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body=%s", name, recorder.Code, recorder.Body.String())
		}
		view := decode[draftView](t, recorder)
		before := saved[:strings.Index(saved, "- id: polish")]
		if !strings.HasPrefix(view.Instructions, before) || !strings.HasSuffix(view.Instructions, "# the end\n") {
			t.Fatalf("%s: lines outside the changed node were rewritten:\n%s", name, view.Instructions)
		}
		if !strings.Contains(view.Instructions, "00123}   # keep the zeros") || !strings.Contains(view.Instructions, "Shorten:") {
			t.Fatalf("%s: instructions:\n%s", name, view.Instructions)
		}
	}
}

func TestEditRefusesAPipelineItCannotPatchBeforeAnyCompletion(t *testing.T) {
	base := strings.Replace(canonical(t, twoNodeDefinition), "text:\n", "text: &t\n", 1)
	store, body := editSetup(t, base)
	completer := &scripted{answers: []string{`{}`}}
	for _, route := range []pipelineRoute{editRoute, editStream} {
		recorder := serveAs(t, route, buildHandler(completer, allListPermissions, store, nil, nil), body)
		if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineUnpatchableCode {
			t.Fatalf("%s: status = %d body=%s", route.name, recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Header().Get("Content-Type"), "event-stream") {
			t.Errorf("%s: the refusal came as a stream", route.name)
		}
	}
	if len(completer.requests) != 0 {
		t.Errorf("completions = %d", len(completer.requests))
	}
}

// ---- 5: set_state ----------------------------------------------------------

func TestSetStateIsTaughtWithADeclarationAndReportedInTheDiff(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	answer := `{"operations":[{"op":"set_state","name":"summary","declaration":{"type":"str","value":"none yet"}}]}`
	completer := &scripted{answers: []string{answer}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	view := decode[draftView](t, recorder)
	if len(view.Diff.StateChanged) != 1 || view.Diff.StateChanged[0] != "summary" || !strings.Contains(view.Instructions, "none yet") {
		t.Fatalf("diff = %+v\n%s", view.Diff, view.Instructions)
	}
	if system := completer.requests[0].Messages[0].Content; !strings.Contains(system, `"declaration": {"type"`) {
		t.Fatalf("the prompt does not show the declaration form")
	}
}

// ---- 6: rewiring a node the model may not write ----------------------------

const httpPipeline = `{"state":{"text":{"type":"str","value":"hi"},"out":{"type":"str"}},"entry_point":"first","nodes":[` +
	`{"id":"first","type":"llm","input":["text"],"input_mapping":{"task":{"type":"fstring","value":"x {text}"}},"output":["out"],"transition":"call"},` +
	`{"id":"call","type":"http","revision":2,"operation":"orders.list","request":{},"response":{"mode":"json"},"output":["out"],"transition":"last"},` +
	`{"id":"last","type":"llm","input":["out"],"input_mapping":{"task":{"type":"fstring","value":"y {out}"}},"output":["out"],"transition":"END"}]}`

func TestAnEdgeOfAnHTTPNodeCanBeRewiredButNothingElseAboutIt(t *testing.T) {
	base := canonical(t, httpPipeline)
	store, body := editSetup(t, base)
	rewire := `{"operations":[{"op":"set_edge","node_id":"call","to":"END"}]}`
	completer := &scripted{answers: []string{rewire}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("a rewire was refused: status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	change := `{"operations":[{"op":"update_node","node_id":"call","set":{"operation":"orders.delete"}}]}`
	completer = &scripted{answers: []string{change, change}}
	recorder = serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	text := recorder.Body.String()
	got := decode[issuesBody](t, recorder)
	if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(got, pipelinedraft.RuleNodeNotAdded, "operations[0]") {
		t.Fatalf("a change of the node was admitted: status = %d body=%s", recorder.Code, text)
	}
}

// ---- 7: the composition check and the application's name -------------------

type namedStore struct {
	versionStore
	name string
}

func (n *namedStore) Get(context.Context, string, string) (applications.Application, error) {
	return applications.Application{Name: n.name}, nil
}

func TestEditRunsTheSaveTimeCompositionCheckOnTheEditedText(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	var gotApp, gotVersion, gotText string
	check := func(_ context.Context, _ string, app objectids.ApplicationID, version objectids.ApplicationVersionID, text string) error {
		gotApp, gotVersion, gotText = app.String(), version.String(), text
		return &apierr.APIError{Status: http.StatusBadRequest, Code: applicationcomposition.Code, Message: "pipelines are nested too deep"}
	}
	answer := `{"operations":[{"op":"update_node","node_id":"polish","set":{"input_mapping":{"task":{"type":"fstring","value":"Shorten: {summary}"}}}}]}`
	completer := &scripted{answers: []string{answer, answer}}
	recorder := serveAs(t, editRoute, handlerWith(completer, allListPermissions, store, nil, nil, v2drafts.WithCompositionCheck(check)), body)
	got := decode[issuesBody](t, recorder)
	if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(got, "R_COMPOSITION", "") {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if gotApp != pipelineApp || gotVersion != pipelineVersion || !strings.Contains(gotText, "Shorten:") {
		t.Errorf("the check saw app=%s version=%s text=%q", gotApp, gotVersion, gotText)
	}
}

func TestAFailedCompositionReadEndsTheClickAsAnErrorWithoutARepair(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	check := func(context.Context, string, objectids.ApplicationID, objectids.ApplicationVersionID, string) error {
		return errors.New("connection reset")
	}
	answer := `{"operations":[{"op":"update_node","node_id":"polish","set":{"output":["summary"]}}]}`
	completer := &scripted{answers: []string{answer, answer}}
	recorder := serveAs(t, editRoute, handlerWith(completer, allListPermissions, store, nil, nil, v2drafts.WithCompositionCheck(check)), body)
	if recorder.Code != http.StatusInternalServerError || len(completer.requests) != 1 || strings.Contains(recorder.Body.String(), "connection reset") {
		t.Fatalf("status = %d completions = %d body=%s", recorder.Code, len(completer.requests), recorder.Body.String())
	}
}

func TestASelfCallIsJudgedByTheApplicationsNameNotTheVersions(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store := &namedStore{versionStore: versionStore{version: applications.Version{Name: "flow", Status: "draft", AgentType: "pipeline", Instructions: base}}, name: "orders"}
	hash := pipelinedraft.InstructionsSHA256(base)
	body := `{"user_description":"call yourself","application_id":"` + pipelineApp + `","version_id":"` + pipelineVersion + `","base_revision":"` + hash + `"}`
	self := `{"operations":[{"op":"add_node","node":{"id":"again","type":"agent","tool":"orders","input":["text"],"input_mapping":{"task":{"type":"variable","value":"text"}},"output":["summary"],"transition":"END"}},` +
		`{"op":"set_edge","node_id":"polish","to":"again"}]}`
	completer := &scripted{answers: []string{self, self}}
	apps := []applications.Application{{ID: "9", Name: "orders"}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, apps), body)
	if recorder.Code != http.StatusUnprocessableEntity || !hasIssue(decode[issuesBody](t, recorder), applicationcomposition.Code, "") {
		t.Fatalf("a self call was admitted: status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

// ---- 8: credentials in state -----------------------------------------------

func withState(entry string) string {
	return strings.Replace(echoDefinition, `"out":{"type":"str"}`, `"out":{"type":"str"},`+entry, 1)
}

func TestAStateValueIsScannedWithItsName(t *testing.T) {
	leaking := withState(`"db_password":{"type":"str","value":"Tr0ub4dor&3xKq9"}`)
	completer := &scripted{answers: []string{leaking, echoDefinition}}
	recorder := serveAs(t, buildRoute, buildHandler(completer, allListPermissions, nil, nil, nil), buildRoute.body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineCredentialsCode || len(completer.requests) != 1 {
		t.Fatalf("status = %d completions = %d body=%s", recorder.Code, len(completer.requests), recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "Tr0ub4dor") {
		t.Error("the value was echoed")
	}
}

func TestAPlainTypeDeclarationOfAPasswordNamedVariableIsNotRefused(t *testing.T) {
	for _, entry := range []string{`"password":"str"`, `"password":{"type":"str"}`} {
		completer := &scripted{answers: []string{withState(entry)}}
		recorder := serveAs(t, buildRoute, buildHandler(completer, allListPermissions, nil, nil, nil), buildRoute.body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body=%s", entry, recorder.Code, recorder.Body.String())
		}
	}
}

func TestASetStateOperationIsScannedWithItsName(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	leaking := `{"operations":[{"op":"set_state","name":"api_key","declaration":{"type":"str","value":"Tr0ub4dor&3xKq9"}}]}`
	completer := &scripted{answers: []string{leaking, leaking}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineCredentialsCode || len(completer.requests) != 1 {
		t.Fatalf("status = %d completions = %d body=%s", recorder.Code, len(completer.requests), recorder.Body.String())
	}
}

// ---- 9: the request is checked before the stream opens ---------------------

func TestABuildStreamRequestWithACredentialIsAPlainRefusal(t *testing.T) {
	completer := &scripted{answers: []string{echoDefinition}}
	body := `{"user_description":"call the api with the key sk-live-abcdefghijklmnopqrstuvwxyz0123456789"}`
	recorder := serveAs(t, buildStream, buildHandler(completer, allListPermissions, nil, nil, nil), body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineCredentialsCode {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Header().Get("Content-Type"), "event-stream") || len(completer.requests) != 0 {
		t.Errorf("content type %q, completions %d", recorder.Header().Get("Content-Type"), len(completer.requests))
	}
}

// ---- 11: an inherited problem is accepted only while its value is the same -

// A saved pipeline whose polish node writes a variable nobody declared.
func undeclaredOutput(t *testing.T) string {
	return canonical(t, strings.Replace(twoNodeDefinition, `"output":["summary"],"transition":"END"`, `"output":["summary","ghost"],"transition":"END"`, 1))
}

func TestAProblemTheSavedPipelineHadStaysAWarningWhileItsValueIsUntouched(t *testing.T) {
	store, body := editSetup(t, undeclaredOutput(t))
	answer := `{"operations":[{"op":"update_node","node_id":"polish","set":{"input_mapping":{"task":{"type":"fstring","value":"Shorten: {summary}"}}}}]}`
	completer := &scripted{answers: []string{answer}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if view := decode[draftView](t, recorder); len(view.Warnings) == 0 {
		t.Fatal("the old problem is not reported as a warning")
	}
}

func TestAnOldProblemTheEditChangedIsTheDraftsOwn(t *testing.T) {
	store, body := editSetup(t, undeclaredOutput(t))
	// The same rule on the same node and field, with the value changed.
	answer := `{"operations":[{"op":"update_node","node_id":"polish","set":{"output":["summary","ghost","summary"]}}]}`
	completer := &scripted{answers: []string{answer, answer}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an old problem the edit rewrote was waved through: status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

// ---- 13: one read of the names per click -----------------------------------

func TestThreeNamesBeyondTheListCostOneReadOfTheNames(t *testing.T) {
	nodes := make([]string, 0, 3)
	names := []string{"tk300", "tk350", "tk433"}
	for i, name := range names {
		next := `"END"`
		if i+1 < len(names) {
			next = fmt.Sprintf(`"n%d"`, i+1)
		}
		nodes = append(nodes, fmt.Sprintf(`{"id":"n%d","type":"toolkit","toolkit_name":%q,"tool":"search","input":[],"output":["out"],"transition":%s}`, i, name, next))
	}
	answer := `{"state":{"out":{"type":"str"}},"entry_point":"n0","nodes":[` + strings.Join(nodes, ",") + `]}`
	toolkits := &pagedToolkits{rows: manyToolkits(450)}
	completer := &scripted{answers: []string{answer}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, toolkits, &pagedApps{}), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// The bounded list is one page; the names are one pass of three pages.
	if toolkits.calls > 4 {
		t.Errorf("the toolkits were read %d times for three names", toolkits.calls)
	}
}

// ---- 14: the bounds of one click -------------------------------------------

func TestSelectedNodeIDsAreBoundedAtTheContractsMaxItems(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, _ := editSetup(t, base)
	ids := make([]string, 129)
	for i := range ids {
		ids[i] = fmt.Sprintf("%q", fmt.Sprintf("n%d", i))
	}
	body := `{"user_description":"x","application_id":"` + pipelineApp + `","version_id":"` + pipelineVersion + `","base_revision":"` +
		pipelinedraft.InstructionsSHA256(base) + `","selected_node_ids":[` + strings.Join(ids, ",") + `]}`
	completer := &scripted{}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineRequestInvalidCode || len(completer.requests) != 0 {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestEveryCompletionHasAnOutputBound(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	edit := &scripted{answers: []string{`{"operations":[{"op":"update_node","node_id":"polish","set":{"output":["summary"]}}]}`}}
	serveAs(t, editRoute, buildHandler(edit, allListPermissions, store, nil, nil), body)
	build := &scripted{answers: []string{echoDefinition}}
	serveAs(t, buildRoute, buildHandler(build, allListPermissions, nil, nil, nil), buildRoute.body)
	for name, completer := range map[string]*scripted{"edit": edit, "build": build} {
		if len(completer.requests) == 0 || completer.requests[0].MaxTokens == nil || *completer.requests[0].MaxTokens <= 0 {
			t.Errorf("%s: no output bound on the completion", name)
		}
	}
}

func TestAnAnswerWithMoreOperationsThanTheBoundIsRefused(t *testing.T) {
	base := canonical(t, twoNodeDefinition)
	store, body := editSetup(t, base)
	ops := make([]string, 0, pipelinedraft.MaxOperations+1)
	for i := 0; i <= pipelinedraft.MaxOperations; i++ {
		ops = append(ops, `{"op":"set_entry_point","node_id":"draft"}`)
	}
	answer := `{"operations":[` + strings.Join(ops, ",") + `]}`
	completer := &scripted{answers: []string{answer, answer}}
	recorder := serveAs(t, editRoute, buildHandler(completer, allListPermissions, store, nil, nil), body)
	if recorder.Code != http.StatusUnprocessableEntity || decode[issuesBody](t, recorder).Code != v2drafts.PipelineTooManyChangesCode {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

// ---- 15: a pipeline child beyond the first 200 is a pipeline ---------------

func TestAPipelineChildBeyondTheListIsLabelledAPipeline(t *testing.T) {
	apps := manyApps(450)
	for i := 0; i < 450; i++ {
		apps = append(apps, applications.Application{ID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("pl%03d", i), AgentType: "pipeline"})
	}
	completer := &scripted{answers: []string{agentAnswer("pl433")}}
	recorder := serveAs(t, buildRoute, withResources(completer, allListPermissions, &pagedToolkits{}, &pagedApps{rows: apps}), buildRoute.body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	view := decode[draftView](t, recorder)
	if len(view.Reach) == 0 || view.Reach[0].Kind != "pipeline" {
		t.Fatalf("reach = %+v", view.Reach)
	}
}
