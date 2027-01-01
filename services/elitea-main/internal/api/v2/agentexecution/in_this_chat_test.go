package agentexecution

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// The flag goes to Main's own record. The decision that the worker reads is the
// one without it, byte for byte.
func TestAnAnswerForTheChatIsNotPartOfTheStoredDecision(t *testing.T) {
	approve := interruptFixture(t, "fanout-interrupt-decision-request-v1.json")
	with := func(value string) []byte {
		return []byte(strings.TrimSuffix(string(approve), "}") + `,"in_this_chat":` + value + `}`)
	}
	for name, test := range map[string]struct {
		body       []byte
		status     int
		inThisChat bool
	}{
		"absent": {approve, http.StatusOK, false},
		"false":  {with("false"), http.StatusOK, false},
		"true":   {with("true"), http.StatusOK, true},
		"null":   {with("null"), http.StatusBadRequest, false},
		"text":   {with(`"yes"`), http.StatusBadRequest, false},
	} {
		useCase := &interruptUseCaseStub{result: domain.DecideResult{
			InterruptKey: interruptTestKey, State: domain.StateDecided, Revision: 2, RequestID: strings.Repeat("ab", 32),
		}}
		w := httptest.NewRecorder()
		newInterruptTestRoute(t, useCase, domain.PermissionDecide).ServeHTTP(w, interruptRequest(http.MethodPost,
			decisionPath("00000000-0000-0000-0000-000000000007", interruptTestResponse, interruptTestKey), test.body))
		if w.Code != test.status || useCase.calls != map[bool]int{true: 1}[test.status == http.StatusOK] {
			t.Errorf("%s: status = %d, calls = %d", name, w.Code, useCase.calls)
			continue
		}
		if test.status == http.StatusOK && (!bytes.Equal(useCase.input.Canonical, approve) || useCase.input.InThisChat != test.inThisChat) {
			t.Errorf("%s: input = %+v", name, useCase.input)
		}
	}
}

func TestTheRefusalsOfAnAnswerForTheChat(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{agentexecutionapp.ErrDiscoveryAnswerOfAnotherPerson, http.StatusForbidden, "agent_hitl_other_person"},
		{agentexecutionapp.ErrDiscoveryAnswerNotOffered, http.StatusBadRequest, "agent_hitl_chat_answer_not_offered"},
	} {
		onCard := httptest.NewRecorder()
		newInterruptTestRoute(t, &interruptUseCaseStub{err: test.err}, domain.PermissionDecide).ServeHTTP(onCard, interruptRequest(http.MethodPost,
			decisionPath("00000000-0000-0000-0000-000000000007", interruptTestResponse, interruptTestKey),
			interruptFixture(t, "fanout-interrupt-decision-request-v1.json")))
		onTurn := httptest.NewRecorder()
		writeStartRequestError(onTurn, httptest.NewRequest(http.MethodPost, "/", nil), test.err)
		for _, w := range []*httptest.ResponseRecorder{onCard, onTurn} {
			if w.Code != test.status || !strings.Contains(w.Body.String(), `"error":"`+test.code+`"`) {
				t.Errorf("%s: status = %d, body = %s", test.code, w.Code, w.Body.String())
			}
		}
	}
}

func TestTheDecisionsOfATurnCarryTheFlag(t *testing.T) {
	decisions, valid := currentHITLDecisions(json.RawMessage(
		`[{"interrupt_id":"a","action":"approve","in_this_chat":true},{"interrupt_id":"b","action":"reject"}]`))
	if !valid || len(decisions) != 2 || !decisions[0].InThisChat || decisions[1].InThisChat {
		t.Fatalf("decisions = %+v, valid = %v", decisions, valid)
	}
	if _, valid := currentHITLDecisions(json.RawMessage(`[{"interrupt_id":"a","action":"approve","in_this_chat":"yes"}]`)); valid {
		t.Fatal("a text was read as a yes")
	}
}
