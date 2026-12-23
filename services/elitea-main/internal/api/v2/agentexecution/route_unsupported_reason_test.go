package agentexecution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// #2020: every refusal of a turn used to answer the same sentence, so a person
// whose chat failed could not say why. A refusal that carries a reason shows
// it; one that carries none (and a dependency's own error text, which is never
// a reason) keeps the generic sentence.
func TestWriteStartErrorNamesTheUnsupportedReason(t *testing.T) {
	const generic = "This agent turn requires the current execution path."
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "bare sentinel",
			err:  agentexecutionapp.ErrUnsupportedCurrentAgentStart,
			want: generic,
		},
		{
			name: "one reason",
			err:  agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalAgentNotInConversation),
			want: "This agent turn cannot start: the agent that should answer is not part of this conversation.",
		},
		{
			name: "typed refusal shown; stage, unknown reason and dependency text stay out",
			err: fmt.Errorf("start: %w", errors.Join(
				agentexecutionapp.UnsupportedCurrentAgentStart("model resolution"),
				agentexecutionapp.UnsupportedCurrentAgentStart("internal stage: join x failed"),
				agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalModelUnavailable),
				errors.New("dial tcp 10.0.0.1:5432: connection refused"),
			)),
			want: "This agent turn cannot start: " + agentexecutionapp.StartRefusalSentence(agentexecutionapp.RefusalModelUnavailable) + ".",
		},
		{
			name: "unknown free-form reason falls back to the generic sentence",
			err:  agentexecutionapp.UnsupportedCurrentAgentStart("join x on table y failed"),
			want: generic,
		},
		{
			name: "the toolkits that stop the turn are named, on one line and bounded",
			err: agentexecutionapp.UnsupportedStartRefusedForToolkits([]string{
				"Product\ncatalogue", "", strings.Repeat("x", 80), "three", "four",
			}),
			want: "This agent turn cannot start: " + agentexecutionapp.StartRefusalSentence(agentexecutionapp.RefusalToolkitInvalid) +
				` ("Product catalogue", "` + strings.Repeat("x", 64) + `...", "three"); remove it from the conversation, then send the message again.`,
		},
		{
			name: "a toolkit refusal without a name keeps the fixed sentence",
			err:  agentexecutionapp.UnsupportedStartRefusedForToolkits(nil),
			want: "This agent turn cannot start: " + agentexecutionapp.StartRefusalSentence(agentexecutionapp.RefusalToolkitInvalid) + ".",
		},
		{
			name: "unregistered code is not shown",
			err:  agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.StartRefusal("made_up")),
			want: generic,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			writeStartError(response, tc.err)
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d", response.Code)
			}
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != "unsupported_agent_execution" || body["message"] != tc.want {
				t.Fatalf("body = %v, want message %q", body, tc.want)
			}
		})
	}
}

func TestWriteStartRequestErrorTypedRefusalsAndStructuredOperatorLogging(t *testing.T) {
	const generic = "This agent turn requires the current execution path."
	codes := []agentexecutionapp.StartRefusal{
		agentexecutionapp.RefusalModelUnavailable,
		agentexecutionapp.RefusalInvalidLLMSettings,
		agentexecutionapp.RefusalInvalidSummarySettings,
		agentexecutionapp.RefusalInvalidContextPolicy,
		agentexecutionapp.RefusalDummyParticipantMissing,
		agentexecutionapp.RefusalResponseMissing,
		agentexecutionapp.RefusalQuestionMissing,
		agentexecutionapp.RefusalRegenerationActor,
		agentexecutionapp.RefusalRegenerationItems,
		agentexecutionapp.RefusalContinuationMismatch,
		agentexecutionapp.RefusalToolkitInvalid,
		agentexecutionapp.RefusalNestedAgentInvalid,
		// Issue 3360: a "Try it" chat whose model joined as an `llm` participant.
		agentexecutionapp.RefusalModelParticipant,
	}
	for _, code := range codes {
		t.Run(string(code), func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)

			req := httptest.NewRequest(http.MethodPost, "/api/v2/agent-execution/start", nil)
			rec := httptest.NewRecorder()
			writeStartRequestError(
				rec, req,
				fmt.Errorf("wrapped: %w", agentexecutionapp.UnsupportedStartRefused(code)),
				slog.Int64("project_id", 7),
				slog.String("conversation_uuid", "8bc66e50-46c4-4e2c-94ec-daec6c596ac0"),
			)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d", rec.Code)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["message"] == generic {
				t.Fatalf("refusal %s fell back to generic message", code)
			}
			want := "This agent turn cannot start: " + agentexecutionapp.StartRefusalSentence(code) + "."
			if body["message"] != want {
				t.Fatalf("message = %q, want %q", body["message"], want)
			}
			logged := logs.String()
			if !strings.Contains(logged, string(code)) ||
				!strings.Contains(logged, "project_id=7") ||
				!strings.Contains(logged, "conversation_uuid=8bc66e50-46c4-4e2c-94ec-daec6c596ac0") {
				t.Fatalf("operator log missing structured diagnostic fields: %s", logged)
			}
		})
	}
}

// #4491: a refusal the sender cannot act on keeps the generic sentence, and
// the operator log names its code.
func TestWriteStartRequestErrorNamesALogOnlyRefusalInTheLogOnly(t *testing.T) {
	for _, code := range []agentexecutionapp.StartRefusal{
		agentexecutionapp.RefusalSourceRefused, agentexecutionapp.RefusalTurnNotStored,
		agentexecutionapp.RefusalHistoryInvalid,
	} {
		t.Run(string(code), func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)
			response := httptest.NewRecorder()
			writeStartRequestError(response, httptest.NewRequest(http.MethodPost, "/", nil),
				fmt.Errorf("wrapped: %w", agentexecutionapp.UnsupportedStartRefused(code)))
			if response.Code != http.StatusUnprocessableEntity ||
				!strings.Contains(response.Body.String(), "This agent turn requires the current execution path.") ||
				strings.Contains(response.Body.String(), string(code)) {
				t.Fatalf("answer = %d %s", response.Code, response.Body)
			}
			if !strings.Contains(logs.String(), "refusal_codes=["+string(code)+"]") {
				t.Fatalf("the log does not name the refusal: %s", logs.String())
			}
		})
	}
}
