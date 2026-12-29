package agentexecution

// Issue 4932: the date note is the worker's, added to the model's copy of the
// message only. What Main stores and reads back (the message row that the
// conversation, the export, the search, the title and the memory extraction
// read) is the typed text. This asserts the leg Main owns: a start that carries
// a time zone hands the admission the typed text, unchanged, both for the
// stored question and for the worker's input, and no part of either holds the
// note or the zone. It cannot show what the worker does; the worker's own tests
// cover the note being a separate trailing part, and that the worker never
// returns the user's message to Main.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestAStartWithATimeZoneStoresAndSendsOnlyWhatThePersonTyped(t *testing.T) {
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables:      json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"Be concise","llm_settings":{"model_name":"test"},"meta":{},"tools":[]}`),
		ChatHistory:    json.RawMessage(`[]`),
	}}
	admissions := newCurrentAttachmentAdmissionStub()
	service, err := NewCurrentApplicationStartService(
		resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	request := validCurrentApplicationStartRequest()
	request.UserInput = "What day is it?"
	request.TimeZone = "America/New_York"
	if _, err := service.StartCurrentApplication(context.Background(), request); err != nil {
		t.Fatalf("StartCurrentApplication() error = %v", err)
	}
	submitted := admissions.requests[0]
	if got := submitted.CurrentTurn.UserInput; got != "What day is it?" {
		t.Fatalf("the stored question = %q, want the typed text", got)
	}
	if !strings.Contains(string(submitted.Input.GetUserInput()), "What day is it?") {
		t.Fatalf("the worker's input = %s, want the typed text", submitted.Input.GetUserInput())
	}
	for name, text := range map[string]string{
		"stored question":     submitted.CurrentTurn.UserInput,
		"question meta":       string(submitted.CurrentTurn.QuestionMeta),
		"worker user input":   string(submitted.Input.GetUserInput()),
		"worker chat history": string(submitted.Input.GetChatHistory()),
	} {
		if strings.Contains(text, "Platform note") || strings.Contains(text, "America/New_York") {
			t.Fatalf("%s holds the date note or the zone: %s", name, text)
		}
	}
	// The zone travels as the run's clock, apart from every text.
	if clock := submitted.Input.GetRunClock(); clock.GetTimeZone() != "America/New_York" {
		t.Fatalf("run clock = %v", clock)
	}
}
