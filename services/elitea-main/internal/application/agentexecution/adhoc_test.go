package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

func TestCurrentAdhocStartBuildsCurrentMainChatInputAndTurn(t *testing.T) {
	toolJSON := json.RawMessage(`[{
  "id":"00000000-0000-0000-0000-000000000051","type":"aha","name":"product","description":"Aha",
  "author_id":"00000000-0000-0000-0000-000000000011","settings":{"selected_tools":["list_products"]},
  "meta":{},"toolkit_name":"product"
}]`)
	resolver := &currentApplicationResolverStub{adhocTarget: CurrentAdhocTarget{
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
		LLMSettings:         json.RawMessage(`{"model_name":"saved","model_project_id":"00000000-0000-0000-0000-000000000007","max_tokens":1024}`),
		Instructions:        "Project chat instructions\n\nUser defaults",
		Tools:               toolJSON,
		ChatHistory:         json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"earlier"}],"additional_kwargs":{}}]`),
		ChatHistoryRefs:     []ChatHistoryRef{{MessageID: "00000000-0000-4000-8000-000000000001"}},
		ConversationMeta:    json.RawMessage(`{"persona":"qa","steps_limit":12,"internal_tools":["internal_mcp","ask_user"]}`),
	}}
	admittedAt := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "execution-adhoc", CommandID: "command-adhoc", Created: true,
		AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
	}}
	freezer := &currentApplicationVersionFreezerStub{}
	service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, freezer, admissions)
	if err != nil {
		t.Fatal(err)
	}
	request := validCurrentAdhocStartRequest()

	outcome, err := service.StartCurrentAdhoc(context.Background(), request)
	if err != nil {
		t.Fatalf("StartCurrentAdhoc() error = %v", err)
	}
	if outcome.ExecutionID != "execution-adhoc" || outcome.CommandID != "command-adhoc" ||
		!outcome.Created || outcome.ResponseMessageID == "" || len(admissions.requests) != 1 {
		t.Fatalf("outcome=%+v admissions=%d", outcome, len(admissions.requests))
	}
	submitted := admissions.requests[0]
	if submitted.CapabilityID != executiondomain.AgentAdhocCapability ||
		submitted.SIOEvent != "chat_predict" || submitted.IdempotencyKey != request.QuestionID ||
		submitted.CurrentTurn != nil || submitted.CurrentAdhocTurn == nil ||
		submitted.CurrentAdhocTurn.Validate() != nil ||
		submitted.CurrentAdhocTurn.TargetParticipantID != resolver.adhocTarget.TargetParticipantID ||
		submitted.CurrentAdhocTurn.ResponseMessageID != outcome.ResponseMessageID {
		t.Fatalf("admission drifted: %+v", submitted)
	}
	if resolver.adhocCalls != 1 || len(resolver.adhocRequests) != 1 || len(freezer.calls) != 1 {
		t.Fatalf("resolver calls=%d requests=%d freezer=%d", resolver.adhocCalls, len(resolver.adhocRequests), len(freezer.calls))
	}
	if submitted.TriggerOrigin != "" {
		t.Fatalf("a composer start carried trigger origin %q", submitted.TriggerOrigin)
	}
	input := submitted.Input
	if input.GetThreadId() != request.ConversationUUID ||
		input.GetConversationId() != request.ConversationUUID ||
		input.GetExecutionGeneration() != request.QuestionID ||
		input.GetPersona() != "qa" || input.GetStepsLimit() != 12 ||
		!bytes.Equal(input.GetUserInput(), []byte(`"follow up"`)) ||
		!bytes.Equal(input.GetChatHistory(), resolver.adhocTarget.ChatHistory) ||
		!bytes.Equal(input.GetInternalTools(), []byte(`["ask_user"]`)) {
		t.Fatalf("ad-hoc input identity drifted: %+v", input)
	}
	var llm map[string]any
	if err := json.Unmarshal(input.GetLlm(), &llm); err != nil {
		t.Fatal(err)
	}
	kwargs, _ := llm["kwargs"].(map[string]any)
	if kwargs["model"] != "requested" || kwargs["model_project_id"] != objectids.ProjectIDFromTestNumber(9).String() ||
		kwargs["temperature"] != float64(0.2) || kwargs["openai_compatible"] != false ||
		kwargs["stream"] != true {
		t.Fatalf("runtime model=%+v", kwargs)
	}
	if _, leaked := kwargs["api_key"]; leaked || bytes.Contains(input.GetLlm(), []byte("must-not-cross")) {
		t.Fatalf("caller credential leaked into durable model input: %s", input.GetLlm())
	}
	var application map[string]any
	if err := json.Unmarshal(input.GetApplication(), &application); err != nil ||
		application["instructions"] != resolver.adhocTarget.Instructions+"\n\n"+builderBlockedNotice {
		// The stub freezer attaches no builder tool, so the builder line
		// (#3745) follows the instructions.
		t.Fatalf("application=%+v error=%v", application, err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(input.GetTools(), &tools); err != nil || len(tools) != 1 ||
		tools[0]["type"] != "aha" {
		t.Fatalf("tools=%+v error=%v", tools, err)
	}
}

func TestCurrentAdhocStartRejectsMalformedConversationOptionsBeforeAdmission(t *testing.T) {
	resolver := &currentApplicationResolverStub{adhocTarget: CurrentAdhocTarget{
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
		LLMSettings:         json.RawMessage(`{"model_name":"saved","model_project_id":"00000000-0000-0000-0000-000000000007"}`),
		Tools:               json.RawMessage(`[]`),
		ChatHistory:         json.RawMessage(`[]`),
		ConversationMeta:    json.RawMessage(`{"persona":"untrusted-persona"}`),
	}}
	admissions := &currentApplicationAdmissionStub{}
	service, err := NewCurrentApplicationStartService(
		resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{},
		&currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.StartCurrentAdhoc(context.Background(), validCurrentAdhocStartRequest())
	if err == nil || len(admissions.requests) != 0 {
		t.Fatalf("error=%v admissions=%d", err, len(admissions.requests))
	}
}

// The application path refuses an authored step limit above the runtime
// ceiling (maxCurrentAgentStepLimit) so the start fails with a stated reason
// instead of the native runtime's opaque invalid_profile. The adhoc path
// forwards the same field from conversation meta and must refuse at the same
// bound — this pins the cap that closed that divergence.
func TestCurrentAdhocStartRejectsAStepLimitAboveTheRuntimeCeiling(t *testing.T) {
	resolver := &currentApplicationResolverStub{adhocTarget: CurrentAdhocTarget{
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
		LLMSettings:         json.RawMessage(`{"model_name":"saved","model_project_id":"00000000-0000-0000-0000-000000000007"}`),
		Tools:               json.RawMessage(`[]`),
		ChatHistory:         json.RawMessage(`[]`),
		ConversationMeta:    json.RawMessage(`{"steps_limit":1025}`),
	}}
	admissions := &currentApplicationAdmissionStub{}
	service, err := NewCurrentApplicationStartService(
		resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{},
		&currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.StartCurrentAdhoc(context.Background(), validCurrentAdhocStartRequest())
	if !errors.Is(err, ErrUnsupportedCurrentAgentStart) || len(admissions.requests) != 0 {
		t.Fatalf("error=%v admissions=%d, want ErrUnsupportedCurrentAgentStart before admission", err, len(admissions.requests))
	}
}

func TestCurrentAdhocStartAcceptsCurrentDefaultMaxTokensSentinel(t *testing.T) {
	resolver := &currentApplicationResolverStub{adhocTarget: CurrentAdhocTarget{
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
		LLMSettings:         json.RawMessage(`{"model_name":"saved","model_project_id":"00000000-0000-0000-0000-000000000007"}`),
		Tools:               json.RawMessage(`[]`), ChatHistory: json.RawMessage(`[]`),
		ConversationMeta: json.RawMessage(`{}`),
	}}
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "execution-adhoc", CommandID: "command-adhoc", Created: true,
	}}
	freezer := &currentApplicationVersionFreezerStub{result: json.RawMessage(`{
  "llm_settings":{"model_name":"requested","model_project_id":"00000000-0000-0000-0000-000000000009","max_tokens":-1,"openai_compatible":true},
  "tools":[]
}`)}
	service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, freezer, admissions)
	if err != nil {
		t.Fatal(err)
	}
	request := validCurrentAdhocStartRequest()
	request.LLMSettings = json.RawMessage(`{
  "model_name":"requested","model_project_id":"00000000-0000-0000-0000-000000000009","max_tokens":-1,"reasoning_effort":"none"
}`)
	if _, err = service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("StartCurrentAdhoc() error = %v", err)
	}
	if len(freezer.calls) != 1 || !bytes.Contains(freezer.calls[0].VersionDetails, []byte(`"max_tokens":-1`)) ||
		len(admissions.requests) != 1 || !bytes.Contains(admissions.requests[0].Input.GetLlm(), []byte(`"max_tokens":-1`)) {
		t.Fatalf("freezer=%s runtime=%s", freezer.calls[0].VersionDetails, admissions.requests[0].Input.GetLlm())
	}
}

func validCurrentAdhocStartRequest() CurrentAdhocStartRequest {
	return CurrentAdhocStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
		ConversationUUID: "8bc66e50-46c4-4e2c-94ec-daec6c596ac0",
		QuestionID:       "e35ed323-212a-4b79-a6d4-8fac7cbeb9f6",
		UserInput:        "follow up",
		InteractionUUID:  "31df012a-300d-4722-9be2-521d987c63a8",
		LLMSettings: json.RawMessage(`{
  "model_name":"requested","model_project_id":"00000000-0000-0000-0000-000000000009","temperature":0.2,
  "api_key":"must-not-cross","base_url":"https://caller.invalid"
}`),
	}
}

// question_id is the admission idempotency key: only its canonical lowercase
// spelling is admitted (ADR-0025 coordinator decision 14, API_CONTRACT.md).
func TestCurrentAdhocStartRequestRequiresCanonicalLowercaseUUIDs(t *testing.T) {
	if err := validCurrentAdhocStartRequest().Validate(); err != nil {
		t.Fatalf("the canonical request: %v", err)
	}
	for name, mutate := range map[string]func(*CurrentAdhocStartRequest){
		"upper-case question_id": func(r *CurrentAdhocStartRequest) {
			r.QuestionID = "E35ED323-212A-4B79-A6D4-8FAC7CBEB9F6"
		},
		"mixed-case question_id": func(r *CurrentAdhocStartRequest) {
			r.QuestionID = "e35ed323-212a-4b79-a6d4-8FAC7CBEB9F6"
		},
		"braced question_id": func(r *CurrentAdhocStartRequest) {
			r.QuestionID = "{e35ed323-212a-4b79-a6d4-8fac7cbeb9f6}"
		},
		"urn question_id": func(r *CurrentAdhocStartRequest) {
			r.QuestionID = "urn:uuid:e35ed323-212a-4b79-a6d4-8fac7cbeb9f6"
		},
		"unhyphenated question_id": func(r *CurrentAdhocStartRequest) {
			r.QuestionID = "e35ed323212a4b79a6d48fac7cbeb9f6"
		},
		"upper-case conversation_uuid": func(r *CurrentAdhocStartRequest) {
			r.ConversationUUID = "8BC66E50-46C4-4E2C-94EC-DAEC6C596AC0"
		},
	} {
		request := validCurrentAdhocStartRequest()
		mutate(&request)
		if err := request.Validate(); !errors.Is(err, ErrInvalidCurrentAgentStart) {
			t.Errorf("%s: Validate() = %v, want ErrInvalidCurrentAgentStart", name, err)
		}
	}
}

func TestCurrentAdhocSnapshotMergeAndValidationResilience(t *testing.T) {
	t.Run("explicit nil clears conflicting dummy key and tolerates stale dummy fields when override sets model", func(t *testing.T) {
		target := CurrentAdhocTarget{
			LLMSettings:      json.RawMessage(`{"model_name":"retired","model_project_id":"00000000-0000-0000-0000-000000000000","temperature":0.6,"reasoning_effort":"bogus","max_tokens":0}`),
			Tools:            json.RawMessage(`[]`),
			ConversationMeta: json.RawMessage(`{}`),
		}
		override := json.RawMessage(`{"model_name":"gpt-6-luna","model_project_id":"00000000-0000-0000-0000-000000000001","temperature":null,"reasoning_effort":"medium"}`)
		encoded, err := currentAdhocSnapshot(override, target)
		if err != nil {
			t.Fatalf("currentAdhocSnapshot() error = %v", err)
		}
		var snapshot map[string]any
		if err := json.Unmarshal(encoded, &snapshot); err != nil {
			t.Fatal(err)
		}
		settings := snapshot["llm_settings"].(map[string]any)
		if settings["model_name"] != "gpt-6-luna" || settings["model_project_id"] != objectids.ProjectIDFromTestNumber(1).String() || settings["reasoning_effort"] != "medium" {
			t.Fatalf("unexpected merged settings: %v", settings)
		}
		if _, present := settings["temperature"]; present {
			t.Fatalf("explicit nil temperature must clear dummy temperature, got %v", settings["temperature"])
		}
	})

	t.Run("accepts temperature 0.0 and emits typed RefusalInvalidLLMSettings on invalid override", func(t *testing.T) {
		target := CurrentAdhocTarget{
			LLMSettings:      json.RawMessage(`{"model_name":"saved","model_project_id":"00000000-0000-0000-0000-000000000007"}`),
			Tools:            json.RawMessage(`[]`),
			ConversationMeta: json.RawMessage(`{}`),
		}
		if _, err := currentAdhocSnapshot(json.RawMessage(`{"model_name":"saved","temperature":0.0}`), target); err != nil {
			t.Fatalf("temperature 0.0 rejected: %v", err)
		}
		_, err := currentAdhocSnapshot(json.RawMessage(`{"model_name":"saved","temperature":1.5}`), target)
		if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalInvalidLLMSettings)) {
			t.Fatalf("expected RefusalInvalidLLMSettings, got err=%v reasons=%v", err, UnsupportedReasons(err))
		}
	})

	t.Run("switching model via turn override clears inherited temperature and reasoning_effort unless overridden", func(t *testing.T) {
		target := CurrentAdhocTarget{
			LLMSettings:      json.RawMessage(`{"model_name":"gpt-4o","model_project_id":"00000000-0000-0000-0000-000000000001","temperature":0.6,"reasoning_effort":"high"}`),
			Tools:            json.RawMessage(`[]`),
			ConversationMeta: json.RawMessage(`{}`),
		}
		encoded, err := currentAdhocSnapshot(json.RawMessage(`{"model_name":"claude-sonnet-5","reasoning_effort":"off"}`), target)
		if err != nil {
			t.Fatalf("currentAdhocSnapshot() model-switch error = %v", err)
		}
		var snapshot map[string]any
		if err := json.Unmarshal(encoded, &snapshot); err != nil {
			t.Fatal(err)
		}
		settings := snapshot["llm_settings"].(map[string]any)
		if settings["model_name"] != "claude-sonnet-5" || settings["reasoning_effort"] != "off" {
			t.Fatalf("unexpected settings after model switch: %v", settings)
		}
		if _, hasTemp := settings["temperature"]; hasTemp {
			t.Fatalf("stale inherited temperature must be cleared on model switch, got %v", settings["temperature"])
		}
	})
}
