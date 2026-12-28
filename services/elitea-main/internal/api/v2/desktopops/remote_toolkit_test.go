package desktopops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/failurelimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	remoteExecution = "0123456789abcdef0123456789abcdef"
	remoteRef       = "tkr1_00112233445566778899aabbccddeeff"
)

// remoteBody is a well-formed call naming the live turn, the version it runs
// and the toolkit reference, plus whatever extra fields a test adds.
func remoteBody(extra string) string {
	body := `"execution_id":"` + remoteExecution + `","application_id":"00000000-0000-0000-0000-000000000011","version_id":"00000000-0000-0000-0000-000000000012","toolkit_ref":"` + remoteRef + `"`
	if extra != "" {
		body += "," + extra
	}
	return "{" + body + "}"
}

type fakeTurns struct {
	turn       localturn.LiveTurn
	err        error
	calls      int
	credential localturn.Credential
}

func (f *fakeTurns) Live(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, credential localturn.Credential, executionID string) (localturn.LiveTurn, error) {
	f.calls++
	f.credential = credential
	if f.err != nil {
		return localturn.LiveTurn{}, f.err
	}
	turn := f.turn
	turn.ExecutionID = executionID
	return turn, nil
}

type fakeAuthorizer struct {
	grant   storage.RemoteToolGrant
	err     error
	request storage.RemoteToolAuthorization
	calls   int
}

func (f *fakeAuthorizer) AuthorizeRemoteTool(_ context.Context, request storage.RemoteToolAuthorization) (storage.RemoteToolGrant, error) {
	f.calls++
	f.request = request
	return f.grant, f.err
}

// fakeLedger is the confirmation ledger's rule in memory: an id is accepted
// when it is the call's next one, or when the request that consumed it repeats
// (same call, same key).
type fakeLedger struct {
	mu       sync.Mutex
	consumed map[string]struct{ call, key string }
	counts   map[string]int
	err      error
}

func (f *fakeLedger) NextConfirmationInterruptID(_ context.Context, _, callDigest string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return localturn.ConfirmationInterruptID(callDigest, f.counts[callDigest]), f.err
}

func (f *fakeLedger) ConsumeConfirmation(_ context.Context, claim localturn.ConfirmationClaim) (localturn.ConfirmationOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return localturn.ConfirmationOutcome{}, f.err
	}
	if f.consumed == nil {
		f.consumed, f.counts = map[string]struct{ call, key string }{}, map[string]int{}
	}
	if used, ok := f.consumed[claim.InterruptID]; ok && used.call == claim.CallDigest && used.key == claim.IdempotencyKey {
		return localturn.ConfirmationOutcome{Accepted: true}, nil
	}
	next := localturn.ConfirmationInterruptID(claim.CallDigest, f.counts[claim.CallDigest])
	if claim.InterruptID != next || !claim.Fresh {
		return localturn.ConfirmationOutcome{NextInterruptID: next}, nil
	}
	f.consumed[claim.InterruptID] = struct{ call, key string }{claim.CallDigest, claim.IdempotencyKey}
	f.counts[claim.CallDigest]++
	return localturn.ConfirmationOutcome{Accepted: true}, nil
}

type recordedAudit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *recordedAudit) Record(_ context.Context, event audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// remoteHandler is a handler whose turn is live (agent 11, version 12) and
// whose authorizer grants a non-sensitive github tool, unless a test swaps
// either out.
func remoteHandler(runs RemoteToolkitUseCase, worker string) (*remoteToolkitHandler, *fakeTurns, *fakeAuthorizer, *recordedAudit) {
	turns := &fakeTurns{turn: localturn.LiveTurn{ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12)}}
	authorizer := &fakeAuthorizer{grant: storage.RemoteToolGrant{
		ToolkitType: "github", ToolkitName: "gh",
		LLMModel: "version-model", LLMSettings: json.RawMessage(`{"temperature":0.2}`),
	}}
	recorder := &recordedAudit{}
	h := newRemoteToolkitHandler(RemoteToolkitDependencies{
		Runs: runs, Worker: worker, Authorizer: authorizer, Turns: turns, Audit: recorder,
		Confirmations: &fakeLedger{},
	})
	return h, turns, authorizer, recorder
}

type fakeToolRuns struct {
	outcome toolkitcalltoolapp.RunOutcome
	err     error
	request toolkitcalltoolapp.RunRequest
	calls   int
}

func (f *fakeToolRuns) RunTool(_ context.Context, request toolkitcalltoolapp.RunRequest) (toolkitcalltoolapp.RunOutcome, error) {
	f.calls++
	f.request = request
	return f.outcome, f.err
}

const remoteURL = "/api/v2/elitea_core/remote_toolkit_call/prompt_lib/00000000-0000-0000-0000-000000000003/00000000-0000-0000-0000-000000000061"

func desktopToken() *auth.User {
	return &auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", AuthType: "token", NativeClientID: "ai.elitea.desktop"}
}

func TestRemoteToolkitRunsTheCallersToolThroughTheSharedUseCase(t *testing.T) {
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{
		ExecutionID: "e1", Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{"created":true}`,
		ToolkitType: "github", ToolName: "create_issue",
	}}
	h, turns, authorizer, recorder := remoteHandler(runs, "python")
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"create_issue","arguments":{"title":"x"},"request_id":"r1"`), desktopToken(), h.serve)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	got := runs.request
	if got.ProjectID != objectids.ProjectIDFromTestNumber(3) || got.ToolkitID != objectids.ToolkitIDFromTestNumber(61) || got.ActorUserID != objectids.UserIDFromTestNumber(7) || got.ToolName != "create_issue" ||
		string(got.Arguments) != `{"title":"x"}` || got.RequestID != "r1" || got.SensitiveApproval != nil ||
		!got.EnforceSensitiveGate ||
		got.LLMModel != "version-model" || string(got.LLMSettings) != `{"temperature":0.2}` {
		t.Fatalf("run request = %+v", got)
	}
	// The turn is read for the caller's credential family (a native session's
	// anchor token and client), which must be the one that started it.
	if turns.credential != (localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000070", NativeClientID: "ai.elitea.desktop"}) {
		t.Fatalf("turn read with credential %+v", turns.credential)
	}
	// The authorization is asked of the TURN's agent, for the version and
	// reference the call names.
	if turns.calls != 1 || authorizer.request != (storage.RemoteToolAuthorization{
		ProjectID: objectids.ProjectIDFromTestNumber(3), ActorID: objectids.UserIDFromTestNumber(7), TurnApplicationID: objectids.ApplicationIDFromTestNumber(11), TurnVersionID: objectids.ApplicationVersionIDFromTestNumber(12), ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12),
		ToolkitID: objectids.ToolkitIDFromTestNumber(61), ToolkitRef: remoteRef, ToolName: "create_issue",
	}) {
		t.Fatalf("authorization = %+v (turn reads %d)", authorizer.request, turns.calls)
	}
	if len(recorder.events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(recorder.events))
	}
	event := recorder.events[0]
	if event.EntityType != remoteToolkitAuditEntity || event.EntityGUID == nil || *event.EntityGUID != objectids.ObjectID(objectids.ToolkitIDFromTestNumber(61)) || event.EntityName != "create_issue" ||
		*event.UserGUID != objectids.UserIDFromTestNumber(7) || *event.ProjectID != objectids.ProjectIDFromTestNumber(3) || *event.StatusCode != http.StatusOK ||
		!strings.Contains(event.Action, remoteExecution) || !strings.Contains(event.Action, `"github.create_issue": ok`) ||
		!strings.Contains(event.Action, "confirmation none") || !strings.Contains(event.Action, "arguments sha256 ") ||
		strings.Contains(event.Action, "title") {
		t.Fatalf("audit event = %+v", event)
	}
	var body map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if body["ok"] != true || body["status"] != "ok" || body["task_id"] != "e1" ||
		body["result"].(map[string]any)["created"] != true {
		t.Fatalf("body = %s", response.Body)
	}
}

func TestRemoteToolkitRefusesABrowserSession(t *testing.T) {
	runs := &fakeToolRuns{}
	h, _, _, _ := remoteHandler(runs, "")
	session := &auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", AuthType: "session"}
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), session, h.serve)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), remoteToolkitRequiresToken) || runs.calls != 0 {
		t.Fatalf("status = %d, body %s, calls %d", response.Code, response.Body, runs.calls)
	}
}

func TestRemoteToolkitWithoutAWorkerAnswers501(t *testing.T) {
	for name, deps := range map[string]RemoteToolkitDependencies{
		"no worker":      {Authorizer: &fakeAuthorizer{}, Turns: &fakeTurns{}},
		"no agent plane": {Runs: &fakeToolRuns{}, Turns: &fakeTurns{}},
		"no local turns": {Runs: &fakeToolRuns{}, Authorizer: &fakeAuthorizer{}},
	} {
		deps.Audit = &recordedAudit{}
		h := newRemoteToolkitHandler(deps)
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
		if response.Code != http.StatusNotImplemented || !strings.Contains(response.Body.String(), "remote_toolkit_unavailable") {
			t.Fatalf("%s: status = %d, body %s", name, response.Code, response.Body)
		}
	}
}

func TestRemoteToolkitBoundsTheRequest(t *testing.T) {
	runs := &fakeToolRuns{}
	h, _, _, _ := remoteHandler(runs, "")
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"no tool name":          {remoteBody(`"arguments":{}`), http.StatusBadRequest},
		"arguments not object":  {remoteBody(`"tool_name":"t","arguments":[1]`), http.StatusBadRequest},
		"two values":            {remoteBody(`"tool_name":"t"`) + ` {}`, http.StatusBadRequest},
		"too large":             {remoteBody(`"tool_name":"t","arguments":{"x":"` + strings.Repeat("a", 1<<20) + `"}`), http.StatusRequestEntityTooLarge},
		"no execution id":       {`{"application_id":"00000000-0000-0000-0000-000000000011","version_id":"00000000-0000-0000-0000-000000000012","toolkit_ref":"` + remoteRef + `","tool_name":"t"}`, http.StatusBadRequest},
		"no version":            {`{"execution_id":"` + remoteExecution + `","application_id":"00000000-0000-0000-0000-000000000011","toolkit_ref":"` + remoteRef + `","tool_name":"t"}`, http.StatusBadRequest},
		"no toolkit ref":        {`{"execution_id":"` + remoteExecution + `","application_id":"00000000-0000-0000-0000-000000000011","version_id":"00000000-0000-0000-0000-000000000012","tool_name":"t"}`, http.StatusBadRequest},
		"malformed ref":         {`{"execution_id":"` + remoteExecution + `","application_id":"00000000-0000-0000-0000-000000000011","version_id":"00000000-0000-0000-0000-000000000012","toolkit_ref":"tkr1_x","tool_name":"t"}`, http.StatusBadRequest},
		"refused confirmation":  {remoteBody(`"tool_name":"t","confirmation":{"approved":false,"approved_at":"2026-10-08T10:00:00Z"}`), http.StatusBadRequest},
		"undated confirmation":  {remoteBody(`"tool_name":"t","confirmation":{"approved":true,"interrupt_id":"hitl_00112233445566778899aabbccddeeff"}`), http.StatusBadRequest},
		"unbound confirmation":  {remoteBody(`"tool_name":"t","confirmation":{"approved":true,"approved_at":"2026-10-08T10:00:00Z"}`), http.StatusBadRequest},
		"malformed interrupt":   {remoteBody(`"tool_name":"t","confirmation":{"approved":true,"approved_at":"2026-10-08T10:00:00Z","interrupt_id":"hitl_x"}`), http.StatusBadRequest},
		"caller-chosen model":   {remoteBody(`"tool_name":"t","llm_model":"expensive-model"`), http.StatusBadRequest},
		"caller model settings": {remoteBody(`"tool_name":"t","llm_settings":{"temperature":1}`), http.StatusBadRequest},
	} {
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, tc.body, desktopToken(), h.serve)
		if response.Code != tc.status {
			t.Errorf("%s: status = %d, body %.200s", name, response.Code, response.Body)
		}
	}
	if runs.calls != 0 {
		t.Fatalf("a refused request reached the use case %d times", runs.calls)
	}
}

func TestRemoteToolkitOutcomesMapToTypedAnswers(t *testing.T) {
	challenge := &executiondomain.ToolkitAuthorizationRequired{
		ToolkitName: "jira", ToolkitType: "mcp", ToolkitID: "61", ServerURL: "https://mcp.example.test",
	}
	for name, tc := range map[string]struct {
		worker  string
		outcome toolkitcalltoolapp.RunOutcome
		status  int
		want    []string
	}{
		"tool error": {"python", toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusToolError, ErrorMessage: "boom"},
			http.StatusOK, []string{`"status":"tool_error"`, `"ok":false`}},
		"authorization": {"python", toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusAuthorizationRequired, AuthorizationRequired: challenge},
			http.StatusConflict, []string{`"error":"mcp_authorization_required"`, `"server_url":"https://mcp.example.test"`, `"toolkit_id":"61"`}},
		"unknown tool": {"python", toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusUnknownTool},
			http.StatusUnprocessableEntity, []string{`"remote_tool_unsupported"`, `"unknown_tool"`}},
		"rust refuses an effectful tool": {"rust", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusRuntimeFailure, ToolName: "create_issue",
			FailureCode: "RUNTIME_ERROR_CODE_V1_UNSUPPORTED_CAPABILITY",
		}, http.StatusUnprocessableEntity, []string{`"worker_refused"`, "read-only", `\"create_issue\"`}},
		// #1292 round 2: the typed refusals keep the documented 422
		// worker_refused with the read-only sentence (round 1 had moved them
		// to UNKNOWN_TOOL, which answered "unknown_tool").
		"rust refuses an effectful tool (typed)": {"rust", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusEffectRefused, ToolName: "create_issue",
			ErrorMessage: executiondomain.ToolkitEffectfulToolMessage,
		}, http.StatusUnprocessableEntity, []string{`"worker_refused"`, "read-only", `\"create_issue\"`}},
		"rust refuses a sensitive tool (typed)": {"rust", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusPolicyRefused, ToolName: "delete_repo",
			ErrorMessage: executiondomain.ToolkitPolicyRefusedMessage,
		}, http.StatusUnprocessableEntity, []string{`"worker_refused"`, "non-sensitive", `\"delete_repo\"`}},
		"rust refuses a sensitive tool (typed status)": {"rust", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusSensitiveRefused, ToolName: "delete_repo",
			ErrorMessage: executiondomain.ToolkitPolicyRefusedMessage,
		}, http.StatusUnprocessableEntity, []string{`"worker_refused"`}},
		// #1292 round 3: a Python-shaped AUTHORIZATION_FAILED is a failure
		// of the run, not a refusal of the tool.
		"python worker's authorization failure is a failure": {"python", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusRuntimeFailure, ToolName: "delete_repo",
			FailureCode: "RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED", ErrorMessage: "Execution authorization failed.",
		}, http.StatusBadGateway, []string{`"remote_toolkit_failed"`}},
		"run credentials refused is a failure, not a refusal": {"rust", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusRuntimeFailure, ToolName: "t",
			FailureCode: "RUNTIME_ERROR_CODE_V1_AUTHORIZATION_FAILED", ErrorMessage: executiondomain.ToolkitRunCredentialsRefusedMessage,
		}, http.StatusBadGateway, []string{`"remote_toolkit_failed"`, "credentials or context"}},
		"provider failure": {"python", toolkitcalltoolapp.RunOutcome{
			Status: toolkitcalltoolapp.RunStatusRuntimeFailure, FailureCode: "RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE", ErrorMessage: "down",
		}, http.StatusBadGateway, []string{`"remote_toolkit_failed"`}},
	} {
		h, _, _, _ := remoteHandler(&fakeToolRuns{outcome: tc.outcome}, tc.worker)
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
		if response.Code != tc.status {
			t.Errorf("%s: status = %d, body %s", name, response.Code, response.Body)
		}
		for _, want := range tc.want {
			if !strings.Contains(response.Body.String(), want) {
				t.Errorf("%s: body %s lacks %s", name, response.Body, want)
			}
		}
	}
}

func TestRemoteToolkitRunErrorsMapToTypedAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"pending":       {&toolkitcalltoolapp.PendingRun{ExecutionID: "e9"}, http.StatusGatewayTimeout, "remote_toolkit_timeout"},
		"not visible":   {toolkitcalltoolapp.ErrToolkitNotVisible, http.StatusNotFound, "toolkit_not_found"},
		"idempotency":   {executionapp.ErrIdempotencyConflict, http.StatusConflict, "idempotency_conflict"},
		"unsupported":   {&toolkitcalltoolapp.UnsupportedToolkitTypeError{ToolkitType: "jira", Reason: "no"}, http.StatusUnprocessableEntity, "remote_tool_unsupported"},
		"invalid":       {toolkitcalltoolapp.ErrInvalidToolRun, http.StatusBadRequest, "invalid_remote_toolkit_call"},
		"settings down": {toolkitcalltoolapp.ErrToolkitSettingsResolutionUnavailable, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now"},
		"other":         {errors.New("x"), http.StatusInternalServerError, "remote_toolkit_failed"},
	} {
		h, _, _, _ := remoteHandler(&fakeToolRuns{err: tc.err}, "")
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: status = %d, body %s", name, response.Code, response.Body)
		}
	}
}

func TestRemoteToolkitRouteRequiresTheCredentialPlane(t *testing.T) {
	if _, err := NewRemoteToolkitRoute(RemoteToolkitDependencies{Runs: &fakeToolRuns{}, Audit: &recordedAudit{}}, apimwZero(), nil); !errors.Is(err, ErrInvalidRoute) {
		t.Fatalf("err = %v", err)
	}
}

// The turn the call names must be live; each refusal is the local turn
// route's own answer, and nothing is authorized or run.
func TestRemoteToolkitRequiresALiveLocalTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"local work off":        {localturn.ErrLocalWorkDisabled, http.StatusForbidden, "local_work_disabled"},
		"not the caller's turn": {localturn.ErrNotFound, http.StatusNotFound, "local_turn_not_found"},
		"committed":             {localturn.ErrAlreadyCommitted, http.StatusConflict, "local_turn_already_committed"},
		"expired":               {localturn.ErrExpired, http.StatusGone, "local_turn_expired"},
		"policy unreadable":     {localturn.ErrUnavailable, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now"},
	} {
		runs := &fakeToolRuns{}
		h, turns, authorizer, recorder := remoteHandler(runs, "python")
		turns.err = tc.err
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"`+tc.code+`"`) ||
			authorizer.calls != 0 || runs.calls != 0 {
			t.Errorf("%s: status = %d, body %s, authorizer %d, runs %d", name, response.Code, response.Body, authorizer.calls, runs.calls)
		}
		if len(recorder.events) != 1 || *recorder.events[0].StatusCode != int32(tc.status) {
			t.Errorf("%s: a refused call is audited too: %+v", name, recorder.events)
		}
	}
}

// What the agent cannot call in a chat turn is refused here, before any run.
func TestRemoteToolkitRefusesWhatTheAgentCannotCall(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"not in the agent": {storage.ErrRemoteToolNotInAgent, http.StatusForbidden, "tool_not_in_agent"},
		"blocked":          {storage.ErrRemoteToolBlocked, http.StatusForbidden, "tool_blocked"},
		"ref mismatch":     {storage.ErrRemoteToolkitRefMismatch, http.StatusForbidden, "toolkit_ref_mismatch"},
		"unresolvable":     {storage.ErrClientApplicationVersionUnresolvable, http.StatusUnprocessableEntity, "application_version_unresolvable"},
		"dependency":       {storage.ErrContentUnavailable, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now"},
	} {
		runs := &fakeToolRuns{}
		h, _, authorizer, _ := remoteHandler(runs, "python")
		authorizer.err = tc.err
		response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"`+tc.code+`"`) || runs.calls != 0 {
			t.Errorf("%s: status = %d, body %s, runs %d", name, response.Code, response.Body, runs.calls)
		}
	}
}

// A sensitive tool pauses exactly as a chat turn does: without a confirmation
// the answer is the HITL interrupt; with one, the approval travels to the
// worker and is audited.
func TestRemoteToolkitSensitiveToolNeedsAConfirmation(t *testing.T) {
	sensitive := &guardrails.SensitiveAction{ActionLabel: "gh.delete_file", PolicyMessage: "Acme requires approval before running the sensitive action 'gh.delete_file'."}
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{}`}}
	h, _, authorizer, recorder := remoteHandler(runs, "python")
	authorizer.grant.Sensitive = sensitive
	fixed := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return fixed }

	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"delete_file","arguments":{"path":"a"}`), desktopToken(), h.serve)
	if response.Code != http.StatusConflict || runs.calls != 0 {
		t.Fatalf("status = %d, runs %d, body %s", response.Code, runs.calls, response.Body)
	}
	interrupt := confirmationInterrupt(t, response)
	if interrupt["guardrail_type"] != "sensitive_tool" ||
		interrupt["action_label"] != "gh.delete_file" || interrupt["policy_message"] != sensitive.PolicyMessage ||
		interrupt["tool_name"] != "delete_file" || interrupt["toolkit_name"] != "gh" || interrupt["toolkit_type"] != "github" ||
		!localturn.ValidConfirmationInterruptID(interrupt["interrupt_id"].(string)) || interrupt["tool_args"] != nil {
		t.Fatalf("confirmation body = %s", response.Body)
	}
	id := interrupt["interrupt_id"].(string)

	confirmed := func(arguments, at, interruptID string) string {
		return remoteBody(`"tool_name":"delete_file","arguments":` + arguments +
			`,"confirmation":{"approved":true,"approved_at":"` + at + `","interrupt_id":"` + interruptID + `"}`)
	}
	response = serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, confirmed(`{"path":"a"}`, "2026-10-08T11:59:30Z", id),
		desktopToken(), h.serve)
	if response.Code != http.StatusOK || runs.calls != 1 {
		t.Fatalf("confirmed: status = %d, runs %d, body %s", response.Code, runs.calls, response.Body)
	}
	approval := runs.request.SensitiveApproval
	if approval == nil || approval.Source != toolkitcalltoolapp.ApprovalSourceUserConfirmation || approval.ApprovedAt != "2026-10-08T11:59:30Z" {
		t.Fatalf("approval = %+v", approval)
	}
	last := recorder.events[len(recorder.events)-1]
	if !strings.Contains(last.Action, "confirmation approved_at 2026-10-08T11:59:30Z") {
		t.Fatalf("audit action = %q", last.Action)
	}

	// The consuming request repeated (the same Idempotency-Key: a retry
	// after a timeout) is the same call and is not refused.
	response = serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, confirmed(`{"path":"a"}`, "2026-10-08T11:59:30Z", id),
		desktopToken(), h.serve)
	if response.Code != http.StatusOK || runs.calls != 2 {
		t.Fatalf("retry of the confirmed call: status = %d, body %s", response.Code, response.Body)
	}
}

// A confirmation approves ONE call, once: the same interrupt id with other
// arguments, or used again by another request, asks again; a stale approval
// asks again. None of them runs anything.
func TestRemoteToolkitConfirmationIsBoundAndSingleUse(t *testing.T) {
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{}`}}
	h, _, authorizer, _ := remoteHandler(runs, "python")
	authorizer.grant.Sensitive = &guardrails.SensitiveAction{ActionLabel: "gh.delete_file", PolicyMessage: "approve"}
	fixed := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return fixed }
	call := func(arguments, at, interruptID, key string) *httptest.ResponseRecorder {
		body := `"tool_name":"delete_file","arguments":` + arguments
		if interruptID != "" {
			body += `,"confirmation":{"approved":true,"approved_at":"` + at + `","interrupt_id":"` + interruptID + `"}`
		}
		request := httptest.NewRequest(http.MethodPost, remoteURL, strings.NewReader(remoteBody(body)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		request = request.WithContext(auth.ContextWithUser(request.Context(), *desktopToken()))
		mux := chi.NewRouter()
		mux.Post(RemoteToolkitPath, h.serve)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	first := confirmationInterrupt(t, call(`{"path":"a"}`, "", "", "k1"))["interrupt_id"].(string)

	// Another call's arguments under this call's approval: asked again, and
	// the interrupt it names is the OTHER call's.
	response := call(`{"path":"b"}`, "2026-10-08T11:59:00Z", first, "k2")
	if response.Code != http.StatusConflict || runs.calls != 0 {
		t.Fatalf("approval reused with other arguments: status = %d, runs %d", response.Code, runs.calls)
	}
	if other := confirmationInterrupt(t, response)["interrupt_id"]; other == first {
		t.Fatal("two calls with different arguments share an interrupt id")
	}
	// A stale approval of the right call: asked again.
	if response := call(`{"path":"a"}`, "2026-10-08T11:40:00Z", first, "k3"); response.Code != http.StatusConflict || runs.calls != 0 {
		t.Fatalf("stale approval: status = %d, runs %d", response.Code, runs.calls)
	}
	// The right call, fresh: runs once.
	if response := call(`{"path":"a"}`, "2026-10-08T11:59:00Z", first, "k4"); response.Code != http.StatusOK || runs.calls != 1 {
		t.Fatalf("bound approval: status = %d, runs %d, body %s", response.Code, runs.calls, response.Body)
	}
	// The same approval presented by another request: used, asked again for
	// the NEXT confirmation of this call.
	response = call(`{"path":"a"}`, "2026-10-08T11:59:00Z", first, "k5")
	if response.Code != http.StatusConflict || runs.calls != 1 {
		t.Fatalf("approval reused: status = %d, runs %d", response.Code, runs.calls)
	}
	second := confirmationInterrupt(t, response)["interrupt_id"].(string)
	if second == first {
		t.Fatal("a consumed interrupt id was handed out again")
	}
	if response := call(`{"path":"a"}`, "2026-10-08T11:59:30Z", second, "k5"); response.Code != http.StatusOK || runs.calls != 2 {
		t.Fatalf("the next approval: status = %d, runs %d", response.Code, runs.calls)
	}
	// Twenty minutes later the approval is stale, but the request that
	// consumed it, polled with the same key and body, is still that call.
	h.now = func() time.Time { return fixed.Add(20 * time.Minute) }
	if response := call(`{"path":"a"}`, "2026-10-08T11:59:30Z", second, "k5"); response.Code != http.StatusOK || runs.calls != 3 {
		t.Fatalf("a poll of the consuming request: status = %d, runs %d", response.Code, runs.calls)
	}
}

func confirmationInterrupt(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Error     string         `json:"error"`
		Interrupt map[string]any `json:"hitl_interrupt"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error != "confirmation_required" ||
		body.Interrupt == nil {
		t.Fatalf("not a confirmation_required answer: %d %s", response.Code, response.Body)
	}
	return body.Interrupt
}

func TestRemoteToolkitRateLimitsEachCaller(t *testing.T) {
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{}`}}
	h, _, _, _ := remoteHandler(runs, "python")
	h.limiter = failurelimit.New(2, time.Minute)
	for i := 0; i < 2; i++ {
		if response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve); response.Code != http.StatusOK {
			t.Fatalf("call %d: status = %d", i, response.Code)
		}
	}
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), desktopToken(), h.serve)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" || runs.calls != 2 {
		t.Fatalf("third call: status = %d, runs %d", response.Code, runs.calls)
	}
	other := &auth.User{ID: "00000000-0000-0000-0000-000000000008", UserID: "00000000-0000-0000-0000-000000000008", TokenID: "00000000-0000-0000-0000-000000000080", AuthType: "token"}
	if response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, remoteBody(`"tool_name":"t"`), other, h.serve); response.Code != http.StatusOK {
		t.Fatalf("another caller: status = %d", response.Code)
	}
}

// Only a run the request admits is charged: a refused or invalid call and a
// poll of a run its key already admitted cost nothing.
func TestRemoteToolkitChargesOnlyAdmittedRuns(t *testing.T) {
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{}`}}
	h, turns, authorizer, _ := remoteHandler(runs, "python")
	h.limiter = failurelimit.New(1, time.Minute)
	serve := func(body string) int {
		return serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL, body, desktopToken(), h.serve).Code
	}
	// Invalid, refused by the turn, refused by the agent: none charged.
	if code := serve(remoteBody(`"arguments":{}`)); code != http.StatusBadRequest {
		t.Fatalf("invalid: %d", code)
	}
	turns.err = localturn.ErrNotFound
	if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusNotFound {
		t.Fatalf("no turn: %d", code)
	}
	turns.err = nil
	authorizer.err = storage.ErrRemoteToolNotInAgent
	if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusForbidden {
		t.Fatalf("not in agent: %d", code)
	}
	authorizer.err = nil
	// Polls of an already admitted run, finished or still going: not charged.
	runs.outcome.Replayed = true
	for i := 0; i < 3; i++ {
		if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusOK {
			t.Fatalf("replayed result %d: %d", i, code)
		}
	}
	runs.err = &toolkitcalltoolapp.PendingRun{ExecutionID: "e1", Replayed: true}
	if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusConflict {
		t.Fatalf("replayed pending: %d", code)
	}
	runs.err = nil
	runs.outcome.Replayed = false
	// The first admitted run is charged, and is the one the limit allows.
	if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusOK {
		t.Fatalf("first admitted run: %d", code)
	}
	if code := serve(remoteBody(`"tool_name":"t"`)); code != http.StatusTooManyRequests {
		t.Fatalf("second admitted run: %d, want 429", code)
	}
}

// A write may be retried after a timeout: the key is required, and a retry
// of a key whose run is still going answers 409 in progress, never a second
// run.
func TestRemoteToolkitRequiresAnIdempotencyKeyAndNeverRunsAReplayTwice(t *testing.T) {
	runs := &fakeToolRuns{}
	h, _, _, _ := remoteHandler(runs, "python")
	router := func(key string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, remoteURL, strings.NewReader(remoteBody(`"tool_name":"t"`)))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		request = request.WithContext(auth.ContextWithUser(request.Context(), *desktopToken()))
		mux := chi.NewRouter()
		mux.Post(RemoteToolkitPath, h.serve)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return recorder
	}
	for _, key := range []string{"", "has space", strings.Repeat("k", 129)} {
		if response := router(key); response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), "idempotency_key_required") {
			t.Fatalf("key %q: status = %d, body %s", key, response.Code, response.Body)
		}
	}
	if runs.calls != 0 {
		t.Fatalf("a keyless call reached the use case %d times", runs.calls)
	}

	runs.err = &toolkitcalltoolapp.PendingRun{ExecutionID: "e1"}
	response := router("call-1")
	if response.Code != http.StatusGatewayTimeout || !strings.Contains(response.Body.String(), "SAME Idempotency-Key") {
		t.Fatalf("first wait: status = %d, body %s", response.Code, response.Body)
	}
	if runs.request.IdempotencyKey != "call-1" {
		t.Fatalf("the key did not reach the admission: %+v", runs.request)
	}
	runs.err = &toolkitcalltoolapp.PendingRun{ExecutionID: "e1", Replayed: true}
	response = router("call-1")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "remote_toolkit_in_progress") ||
		!strings.Contains(response.Body.String(), `"task_id":"e1"`) {
		t.Fatalf("replay: status = %d, body %s", response.Code, response.Body)
	}
}

// TestRemoteToolkitStampsAttributionExecutionID is #1238: a remote call runs
// as its own toolkit.call_tool execution, so the run carries the verified
// local turn's id for its metered web spend to be attributed to the turn.
func TestRemoteToolkitStampsAttributionExecutionID(t *testing.T) {
	runs := &fakeToolRuns{outcome: toolkitcalltoolapp.RunOutcome{
		ExecutionID: "e1", Status: toolkitcalltoolapp.RunStatusOK, ResultJSON: `{}`,
		ToolkitType: "web", ToolName: "web_search",
	}}
	h, turns, authorizer, _ := remoteHandler(runs, "rust")
	turns.turn.Web = true
	authorizer.grant.ToolkitType = "web"
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"web_search","arguments":{"query":"tokio"}`), desktopToken(), h.serve)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if runs.request.AttributionExecutionID != remoteExecution {
		t.Fatalf("attribution = %q, want the turn %q", runs.request.AttributionExecutionID, remoteExecution)
	}
}

// TestRemoteToolkitRefusesWebWhenLocalWorkWebOff and its host_intel twin pin
// the server half of local_work.web / local_work.host_intel (absent = off):
// the call is refused before anything runs.
func TestRemoteToolkitRefusesWebWhenLocalWorkWebOff(t *testing.T) {
	assertLocalWorkPolicyRefuses(t, "web", "web_search")
}

// The project-credentialed Tavily toolkit is the web family pinned to Tavily
// (#2261): it follows the same switch.
func TestRemoteToolkitRefusesTavilyWhenLocalWorkWebOff(t *testing.T) {
	assertLocalWorkPolicyRefuses(t, "tavily", "web_search")
}

func TestRemoteToolkitRefusesHostIntelWhenPolicyOff(t *testing.T) {
	assertLocalWorkPolicyRefuses(t, "host_intel", "internet_host_lookup")
}

func assertLocalWorkPolicyRefuses(t *testing.T, toolkitType, toolName string) {
	t.Helper()
	runs := &fakeToolRuns{}
	h, turns, authorizer, recorder := remoteHandler(runs, "rust")
	// The other toolkit's switch is on; it must not open this one.
	turns.turn.Web, turns.turn.HostIntel = toolkitType != "web" && toolkitType != "tavily", toolkitType != "host_intel"
	authorizer.grant.ToolkitType = toolkitType
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"`+toolName+`","arguments":{}`), desktopToken(), h.serve)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), localWorkPolicyRefused) {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if runs.calls != 0 {
		t.Fatal("a refused call reached the run")
	}
	if len(recorder.events) != 1 || !strings.Contains(recorder.events[0].Action, "policy_refused") {
		t.Fatalf("audit = %+v", recorder.events)
	}
}
