package localturns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeUseCase struct {
	startErr  error
	commitErr error
	started   localturn.StartRequest
	committed localturn.CommitRequest
}

func (f *fakeUseCase) Start(_ context.Context, request localturn.StartRequest) (localturn.StartOutcome, error) {
	f.started = request
	return localturn.StartOutcome{
		ExecutionID: "0123456789abcdef0123456789abcdef", QuestionID: request.QuestionID,
		ExpiresAt: time.Unix(0, 0), Created: true,
		Recall: localturn.MemoryRecall{Text: "recall", Count: 1, IDs: []string{"00000000-0000-0000-0000-000000000009"}},
	}, f.startErr
}

func (f *fakeUseCase) Commit(_ context.Context, request localturn.CommitRequest) (localturn.CommittedTurn, error) {
	f.committed = request
	return localturn.CommittedTurn{ExecutionID: request.ExecutionID, Created: true}, f.commitErr
}

// serve runs one handler with the principal on the context, as apimw.Auth
// leaves it, and the chi route params the router would set.
func serve(t *testing.T, h http.HandlerFunc, user *auth.User, path, pattern, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post(pattern, func(w http.ResponseWriter, r *http.Request) {
		if user != nil {
			r = r.WithContext(auth.ContextWithUser(r.Context(), *user))
		}
		h(w, r)
	})
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func tokenUser() *auth.User {
	return &auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", AuthType: "token", NativeClientID: "ai.elitea.desktop"}
}

const startURL = "/api/v2/elitea_core/local_turn/prompt_lib/00000000-0000-0000-0000-000000000001/6f1c2d3e-4a5b-4c6d-8e7f-901234567890"

func TestStartPassesTheTokenPrincipalAndAnswersTheRecall(t *testing.T) {
	useCase := &fakeUseCase{}
	h := &handler{useCase: useCase}
	response := serve(t, h.start, tokenUser(), startURL, StartPath,
		`{"question_id":"11111111-2222-4333-8444-555555555555","user_input":"hi","participant_id":"00000000-0000-0000-0000-000000000003"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if useCase.started.TokenID != "00000000-0000-0000-0000-000000000070" || useCase.started.NativeClientID != "ai.elitea.desktop" ||
		useCase.started.ActorUserID != objectids.UserIDFromTestNumber(7) || useCase.started.ParticipantID != objectids.ParticipantIDFromTestNumber(3) ||
		useCase.started.ConversationUUID != "6f1c2d3e-4a5b-4c6d-8e7f-901234567890" {
		t.Fatalf("start request = %+v", useCase.started)
	}
	var body map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	recall, _ := body["memory_recall"].(map[string]any)
	if recall["text"] != "recall" || recall["count"] != float64(1) {
		t.Fatalf("memory_recall = %v", body["memory_recall"])
	}
}

// ADR-0050 decision 7f (contract 1.47): the start passes the address and
// the later turn to the use case, and answers the routed order and where
// the agent runs.
func TestStartPassesTheFloorAndAnswersTheRoutedOrder(t *testing.T) {
	useCase := &floorUseCase{}
	h := &handler{useCase: useCase}
	response := serve(t, h.start, tokenUser(), startURL, StartPath,
		`{"question_id":"11111111-2222-4333-8444-555555555555","user_input":"hi","participant_id":"00000000-0000-0000-0000-000000000003",`+
			`"addressed_to":["00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000004"],"floor_turn":{"question_id":"11111111-2222-4333-8444-666666666666","position":1}}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if len(useCase.started.AddressedTo) != 2 || useCase.started.AddressedTo[1] != objectids.ParticipantIDFromTestNumber(4) ||
		useCase.started.FloorTurn == nil || useCase.started.FloorTurn.Position != 1 ||
		useCase.started.FloorTurn.QuestionID != "11111111-2222-4333-8444-666666666666" {
		t.Fatalf("start request = %+v", useCase.started)
	}
	var body struct {
		Executor string `json:"executor"`
		Floor    struct {
			QuestionID string                    `json:"question_id"`
			Position   int                       `json:"position"`
			Targets    []objectids.ParticipantID `json:"targets"`
			Agents     []struct {
				ParticipantID objectids.ParticipantID `json:"participant_id"`
				Name          string                  `json:"name"`
				Executor      string                  `json:"executor"`
			} `json:"agents"`
		} `json:"floor"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Executor != "cloud" || body.Floor.Position != 1 || len(body.Floor.Targets) != 2 ||
		len(body.Floor.Agents) != 2 || body.Floor.Agents[1].Executor != "cloud" || body.Floor.Agents[0].Name != "Coder" {
		t.Fatalf("answer = %s", response.Body)
	}
}

type floorUseCase struct{ fakeUseCase }

func (f *floorUseCase) Start(ctx context.Context, request localturn.StartRequest) (localturn.StartOutcome, error) {
	outcome, err := f.fakeUseCase.Start(ctx, request)
	outcome.Executor = localturn.ExecutorCloud
	outcome.Floor = &localturn.FloorStarted{
		QuestionID: "11111111-2222-4333-8444-666666666666", Position: 1, Targets: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3), objectids.ParticipantIDFromTestNumber(4)},
		Agents: []localturn.FloorAgent{
			{ParticipantID: objectids.ParticipantIDFromTestNumber(3), Name: "Coder", Executor: localturn.ExecutorLocal},
			{ParticipantID: objectids.ParticipantIDFromTestNumber(4), Name: "Reviewer", Executor: localturn.ExecutorCloud},
		},
	}
	return outcome, err
}

func TestStartRefusesABrowserSession(t *testing.T) {
	h := &handler{useCase: &fakeUseCase{}}
	session := &auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", AuthType: "session"}
	response := serve(t, h.start, session, startURL, StartPath, `{}`)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "local_turn_requires_token") {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
}

func TestUseCaseErrorsMapToTypedAnswers(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{localturn.ErrLocalWorkDisabled, http.StatusForbidden, "local_work_disabled"},
		{localturn.ErrInvalid, http.StatusBadRequest, "invalid_local_turn"},
		{localturn.ErrNotFound, http.StatusNotFound, "local_turn_not_found"},
		{localturn.ErrParticipant, http.StatusUnprocessableEntity, "local_turn_participant"},
		{localturn.ErrConflict, http.StatusConflict, "local_turn_conflict"},
		{localturn.ErrAlreadyCommitted, http.StatusConflict, "local_turn_already_committed"},
		{localturn.ErrExpired, http.StatusGone, "local_turn_expired"},
		{localturn.ErrThreadExecutorIsCloud, http.StatusConflict, "thread_executor_is_cloud"},
		{localturn.ErrUnavailable, http.StatusServiceUnavailable, "local_turn_unavailable"},
		{localturn.ErrAgentTargetRequired, http.StatusUnprocessableEntity, "agent_target_required"},
		{localturn.ErrAddressee, http.StatusUnprocessableEntity, "addressee_not_in_conversation"},
		{localturn.ErrFloorTurn, http.StatusConflict, "floor_turn_refused"},
		{localturn.ErrFloorSuperseded, http.StatusConflict, "floor_turn_superseded"},
	} {
		h := &handler{useCase: &fakeUseCase{startErr: tc.err, commitErr: tc.err}}
		response := serve(t, h.start, tokenUser(), startURL, StartPath, `{}`)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%v: status = %d, body %s", tc.err, response.Code, response.Body)
		}
	}
}

func TestCommitDecodesTheBody(t *testing.T) {
	useCase := &fakeUseCase{}
	h := &handler{useCase: useCase}
	response := serve(t, h.commit, tokenUser(),
		"/api/v2/elitea_core/local_turn_commit/prompt_lib/00000000-0000-0000-0000-000000000001/0123456789abcdef0123456789abcdef", CommitPath,
		`{"user_message":{"content":"q"},"steering_messages":[{"content":"s1"},{"content":"s2"}],
		  "assistant_message":{"content":"a","is_error":false},
		  "tool_calls":{"r":{"tool_name":"shell"}},"thinking_steps":[{"type":"thinking"}],
		  "hitl_exchanges":[{"interrupt_id":"i","kind":"k","prompt":"p","decision":"approve"}],
		  "local_work":{"sandbox_mode":"read-only","commands":[{"command":"ls"}],"paths_touched":["a"]}}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	got := useCase.committed
	if got.ExecutionID != "0123456789abcdef0123456789abcdef" || got.UserMessage != "q" || got.AssistantMessage != "a" ||
		len(got.ThinkingSteps) != 1 || len(got.HITLExchanges) != 1 || got.Report.SandboxMode != "read-only" ||
		len(got.Report.Commands) != 1 || len(got.Report.Paths) != 1 || !strings.Contains(string(got.ToolCalls), "shell") ||
		strings.Join(got.SteeringMessages, ",") != "s1,s2" {
		t.Fatalf("commit request = %+v", got)
	}
	// The commit carries the caller's credential family, which the store
	// compares with the one that started the turn.
	if got.Credential != (localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000070", NativeClientID: "ai.elitea.desktop"}) {
		t.Fatalf("commit credential = %+v", got.Credential)
	}
	trailing := serve(t, h.commit, tokenUser(),
		"/api/v2/elitea_core/local_turn_commit/prompt_lib/00000000-0000-0000-0000-000000000001/0123456789abcdef0123456789abcdef", CommitPath, `{} {}`)
	if trailing.Code != http.StatusBadRequest {
		t.Fatalf("two JSON values: status = %d", trailing.Code)
	}
}

// TestCommitDecodesTheSignalContract (ADR-0058 E9.8a, contract 1.79): the
// desktop's `signal_contract: 1` reaches the use case, an absent one stays
// absent (a desktop from before), and a value that is not an integer is a
// malformed body.
func TestCommitDecodesTheSignalContract(t *testing.T) {
	const path = "/api/v2/elitea_core/local_turn_commit/prompt_lib/00000000-0000-0000-0000-000000000001/0123456789abcdef0123456789abcdef"
	useCase := &fakeUseCase{}
	h := &handler{useCase: useCase}
	response := serve(t, h.commit, tokenUser(), path, CommitPath,
		`{"user_message":{"content":"q"},"assistant_message":{"content":"a"},"signal_contract":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if got := useCase.committed.SignalContract; got == nil || *got != localturn.SignalContractOutcomeKinds {
		t.Fatalf("signal_contract = %v, want 1", got)
	}
	response = serve(t, h.commit, tokenUser(), path, CommitPath,
		`{"user_message":{"content":"q"},"assistant_message":{"content":"a"}}`)
	if response.Code != http.StatusOK || useCase.committed.SignalContract != nil {
		t.Fatalf("absent signal_contract: status %d, decoded %v", response.Code, useCase.committed.SignalContract)
	}
	response = serve(t, h.commit, tokenUser(), path, CommitPath,
		`{"user_message":{"content":"q"},"assistant_message":{"content":"a"},"signal_contract":"1"}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("a string signal_contract: status = %d, want 400", response.Code)
	}
}
