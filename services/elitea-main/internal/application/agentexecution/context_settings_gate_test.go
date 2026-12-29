package agentexecution

import (
	"context"
	"encoding/json"
	"errors"

	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextsettings"
	"google.golang.org/protobuf/proto"
)

type contextPolicyStub struct {
	strategy        contextsettings.Strategy
	frozen          FrozenContextPolicy
	err             error
	reads, restores int
}

func (s *contextPolicyStub) ContextStrategy(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, conversation string) (contextsettings.Strategy, error) {
	s.reads++
	if project != objectids.ProjectIDFromTestNumber(7) || actor != objectids.UserIDFromTestNumber(11) || conversation != validCurrentApplicationStartRequest().ConversationUUID {
		return contextsettings.Strategy{}, ErrInvalidCurrentAgentStart
	}
	if err := ctx.Err(); err != nil {
		return contextsettings.Strategy{}, err
	}
	return s.strategy, s.err
}
func (s *contextPolicyStub) ContinuationContextPolicy(_ context.Context, project objectids.ProjectID, actor objectids.UserID, conversation string, response string, generation string) (FrozenContextPolicy, error) {
	s.restores++
	if project != objectids.ProjectIDFromTestNumber(7) || actor != objectids.UserIDFromTestNumber(11) || conversation != validCurrentApplicationStartRequest().ConversationUUID || response != validCurrentRegenerationRequest().ResponseMessageID || generation != validCurrentRegenerationRequest().RegenerationID {
		return FrozenContextPolicy{}, ErrInvalidCurrentAgentStart
	}
	return s.frozen, s.err
}

func contextDeliveryFixture(t *testing.T, source *contextPolicyStub) (*CurrentApplicationStartService, *currentApplicationAdmissionStub, *currentApplicationResolverStub) {
	t.Helper()
	request := validCurrentApplicationStartRequest()
	resolver := &currentApplicationResolverStub{
		target:             CurrentApplicationTarget{ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), Variables: json.RawMessage(`[]`), ChatHistory: json.RawMessage(`[]`), VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"Keep this instruction","llm_settings":{"model_name":"model","model_project_id":"00000000-0000-0000-0000-000000000007"},"tools":[]}`)},
		adhocTarget:        CurrentAdhocTarget{TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), LLMSettings: json.RawMessage(`{"model_name":"model","model_project_id":"00000000-0000-0000-0000-000000000007"}`), Tools: json.RawMessage(`[]`), ChatHistory: json.RawMessage(`[]`), ConversationMeta: json.RawMessage(`{}`)},
		regenerationTarget: CurrentRegenerationTarget{Kind: CurrentRegenerationApplication, ConversationUUID: request.ConversationUUID, TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), QuestionID: request.QuestionID, UserInput: request.UserInput},
		continuationTarget: CurrentContinuationTarget{ContinuationKind: CurrentContinuationOutputLimit, Kind: CurrentRegenerationApplication, TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), QuestionID: request.QuestionID, UserInput: request.UserInput, ThreadID: request.ConversationUUID, ExecutionGeneration: validCurrentRegenerationRequest().RegenerationID, OutputLimitSequence: 1},
	}
	admissions := &currentApplicationAdmissionStub{}
	freezer, _ := summaryFreezer(t)
	service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, freezer, admissions)
	if err != nil {
		t.Fatal(err)
	}
	service.WithContextPolicy(source)
	return service, admissions, resolver
}

func TestContextPolicyReachesStartAndRegenerateWithAuthorizedSummary(t *testing.T) {
	for _, mode := range []string{"application", "adhoc", "regenerate_application", "regenerate_adhoc"} {
		t.Run(mode, func(t *testing.T) {
			source := &contextPolicyStub{strategy: contextsettings.Resolve([]byte(`{"budget_mode":"full","preserve_recent_messages":9,"summary_llm_settings":{"model_name":"claude-summary","model_project_id":"00000000-0000-0000-0000-000000000001","max_tokens":1024}}`), contextsettings.UserDefaults{})}
			service, admissions, resolver := contextDeliveryFixture(t, source)
			var err error
			switch mode {
			case "application":
				_, err = service.StartCurrentApplication(t.Context(), validCurrentApplicationStartRequest())
			case "adhoc":
				request := validCurrentAdhocStartRequest()
				request.LLMSettings = json.RawMessage(`{}`)
				_, err = service.StartCurrentAdhoc(t.Context(), request)
			default:
				if mode == "regenerate_adhoc" {
					resolver.regenerationTarget.Kind = CurrentRegenerationAdhoc
				}
				_, err = service.RegenerateCurrentAgent(t.Context(), validCurrentRegenerationRequest())
			}
			if err != nil || len(admissions.requests) != 1 {
				t.Fatalf("delivery failed: %v, admissions=%d", err, len(admissions.requests))
			}
			input := admissions.requests[0].Input
			var settings map[string]any
			if err := json.Unmarshal(input.ContextSettings, &settings); err != nil {
				t.Fatal(err)
			}
			if settings["budget_mode"] != "full" || settings["max_context_tokens"] != nil || settings["preserve_recent_messages"] != float64(9) || settings["summary_llm_settings"] != nil {
				t.Fatalf("incorrect worker projection: %s", input.ContextSettings)
			}
			if input.SummaryModel == nil || input.SummaryModel.ModelContextLimits.ContextWindowTokens != 32000 || input.ModelContextLimits == nil {
				t.Fatal("authorized limits missing")
			}
			var model map[string]any
			if err := json.Unmarshal(input.SummaryModel.LlmSettings, &model); err != nil {
				t.Fatal(err)
			}
			if model["model_name"] != "claude-summary" || model["max_tokens"] != float64(1024) || source.reads != 1 || source.restores != 0 {
				t.Fatalf("incorrect summary or source: %v, %+v", model, source)
			}
		})
	}
}

func TestContinuationRestoresFrozenPolicyWithoutReadingChangedDefaults(t *testing.T) {
	for _, kind := range []CurrentRegenerationKind{CurrentRegenerationApplication, CurrentRegenerationAdhoc} {
		source := &contextPolicyStub{strategy: contextsettings.Resolve([]byte(`{"enabled":false,"budget_mode":"full"}`), contextsettings.UserDefaults{}), frozen: FrozenContextPolicy{TaskLLM: json.RawMessage(`{"kwargs":{"model":"model","model_project_id":"00000000-0000-0000-0000-000000000007","max_tokens":8192}}`), Settings: json.RawMessage(`{"enabled":true,"budget_mode":"balanced","preserve_recent_messages":9}`), SummaryModel: &runtimev1.SummaryModelSnapshotV1{LlmSettings: []byte(`{"model_name":"claude-summary","model_project_id":"00000000-0000-0000-0000-000000000001","max_tokens":4000}`), ModelContextLimits: &runtimev1.ModelContextLimitsV1{ContextWindowTokens: 32000, MaxOutputTokens: 4000}}, RunClock: json.RawMessage(`{"local_date":"2026-12-24","time_zone":"Asia/Tokyo"}`)}}
		service, admissions, resolver := contextDeliveryFixture(t, source)
		resolver.continuationTarget.Kind = kind
		request := CurrentContinuationRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ConversationUUID: validCurrentApplicationStartRequest().ConversationUUID, ResponseMessageID: validCurrentRegenerationRequest().ResponseMessageID, Kind: CurrentContinuationOutputLimit}
		if _, err := service.ContinueCurrentAgent(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		if len(admissions.requests) != 1 || source.reads != 0 || source.restores != 1 {
			t.Fatalf("continuation read new settings: %+v", source)
		}
		input := admissions.requests[0].Input
		if string(input.ContextSettings) != string(source.frozen.Settings) || !proto.Equal(input.SummaryModel, source.frozen.SummaryModel) {
			t.Fatal("continuation changed frozen policy")
		}
		// Issue 4932: an approval answered days later continues the same run,
		// so its agents are told the date the run started with.
		stamped, err := stampRunClock(input, time.Date(2027, 1, 3, 9, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if got := inputClock(t, stamped); got != (runClock{LocalDate: "2026-12-24", TimeZone: "Asia/Tokyo"}) {
			t.Fatalf("%s: a continuation changed the date of its run: %+v", kind, got)
		}
	}
}

func TestContextPolicyFailurePreventsAdmission(t *testing.T) {
	for _, failure := range []error{context.Canceled, errors.New("settings unavailable")} {
		source := &contextPolicyStub{strategy: contextsettings.DefaultStrategy(), err: failure}
		service, admissions, _ := contextDeliveryFixture(t, source)
		if _, err := service.StartCurrentApplication(t.Context(), validCurrentApplicationStartRequest()); !errors.Is(err, failure) || len(admissions.requests) != 0 {
			t.Fatalf("failure ignored: %v", err)
		}
	}
}

func TestAdhocContinuationRestoresAdmittedModelWithEmptyOrChangedParticipant(t *testing.T) {
	for _, saved := range []string{`{}`, `{"model_name":"changed","model_project_id":"00000000-0000-0000-0000-000000000099","reasoning_effort":"high"}`} {
		source := &contextPolicyStub{frozen: FrozenContextPolicy{Settings: json.RawMessage(`{}`), TaskLLM: json.RawMessage(`{"kwargs":{"model":"model","model_project_id":"00000000-0000-0000-0000-000000000007","max_tokens":4096,"temperature":0.2,"api_key":"must-not-copy","openai_compatible":false}}`)}}
		service, admissions, resolver := contextDeliveryFixture(t, source)
		resolver.continuationTarget.Kind = CurrentRegenerationAdhoc
		resolver.adhocTarget.LLMSettings = json.RawMessage(saved)
		request := CurrentContinuationRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ConversationUUID: validCurrentApplicationStartRequest().ConversationUUID, ResponseMessageID: validCurrentRegenerationRequest().ResponseMessageID, Kind: CurrentContinuationOutputLimit}
		if _, err := service.ContinueCurrentAgent(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		var actual struct {
			Kwargs map[string]any `json:"kwargs"`
		}
		if err := json.Unmarshal(admissions.requests[0].Input.Llm, &actual); err != nil {
			t.Fatal(err)
		}
		if actual.Kwargs["model"] != "model" || actual.Kwargs["model_project_id"] != objectids.ProjectIDFromTestNumber(7).String() || actual.Kwargs["max_tokens"] != float64(4096) || actual.Kwargs["api_key"] != nil || actual.Kwargs["reasoning_effort"] != nil || actual.Kwargs["openai_compatible"] != true {
			t.Fatalf("selection was not reauthorized: %v", actual.Kwargs)
		}
		if source.restores != 1 {
			t.Fatalf("restores=%d", source.restores)
		}
	}
}

func TestAdhocContinuationRejectsUnavailableFrozenModel(t *testing.T) {
	source := &contextPolicyStub{frozen: FrozenContextPolicy{Settings: json.RawMessage(`{}`), TaskLLM: json.RawMessage(`{"kwargs":{"model":"not-authorized","model_project_id":"00000000-0000-0000-0000-000000000007"}}`)}}
	service, admissions, resolver := contextDeliveryFixture(t, source)
	resolver.continuationTarget.Kind = CurrentRegenerationAdhoc
	request := CurrentContinuationRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ConversationUUID: validCurrentApplicationStartRequest().ConversationUUID, ResponseMessageID: validCurrentRegenerationRequest().ResponseMessageID, Kind: CurrentContinuationOutputLimit}
	if _, err := service.ContinueCurrentAgent(t.Context(), request); !errors.Is(err, ErrUnsupportedCurrentAgentStart) || len(admissions.requests) != 0 {
		t.Fatalf("unavailable model admitted: %v", err)
	}
}

func TestContinuationModelSelectionRejectsCatalogFallback(t *testing.T) {
	original := json.RawMessage(`{"model_name":"original","model_project_id":"00000000-0000-0000-0000-000000000007"}`)
	for _, frozen := range []string{`{"llm_settings":{"model_name":"default","model_project_id":"00000000-0000-0000-0000-000000000007"}}`, `{"llm_settings":{"model_name":"original","model_project_id":"00000000-0000-0000-0000-000000000008"}}`} {
		err := validateContinuationModelSelection(original, json.RawMessage(frozen), false)
		if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalContinuationMismatch)) {
			t.Fatalf("different model accepted or untyped: %v", err)
		}
	}
	// Forged JSON model_fallback field must not bypass continuation validation when out-of-band flag is false.
	err := validateContinuationModelSelection(original, json.RawMessage(`{"llm_settings":{"model_name":"default","model_project_id":"00000000-0000-0000-0000-000000000001"},"model_fallback":true}`), false)
	if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalContinuationMismatch)) {
		t.Fatalf("forged JSON model_fallback accepted: %v", err)
	}
	if err := validateContinuationModelSelection(original, json.RawMessage(`{"llm_settings":{"model_name":"default","model_project_id":"00000000-0000-0000-0000-000000000001"}}`), true); err != nil {
		t.Fatalf("authorized catalog fallback rejected: %v", err)
	}
}

func TestContinuationRevalidatesRetiredSummaryAndAllowsRetiredAdhocModelFallback(t *testing.T) {
	models := currentAgentModelCatalogForTest(true)
	lowTier := true
	defaultName := "model"
	defaultProject := objectids.ProjectIDFromTestNumber(7)
	models.response.DefaultModelName = &defaultName
	models.response.DefaultModelProjectID = &defaultProject
	models.response.Items = append(models.response.Items, configurationapp.CurrentModelCatalogItem{
		Name: "global.openai.gpt-6-luna", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, LowTier: &lowTier,
		ContextWindow: ptrModelLimit(64000), MaxOutputTokens: ptrModelLimit(8192),
	})
	freezer, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, models,
		&currentAgentGuardrailStub{}, &currentProjectContextStub{}, objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	source := &contextPolicyStub{
		frozen: FrozenContextPolicy{
			TaskLLM:      json.RawMessage(`{"kwargs":{"model":"retired-adhoc","model_project_id":"00000000-0000-0000-0000-000000000007"}}`),
			Settings:     json.RawMessage(`{"enabled":true,"budget_mode":"balanced"}`),
			SummaryModel: &runtimev1.SummaryModelSnapshotV1{LlmSettings: []byte(`{"model_name":"retired-summary","model_project_id":"00000000-0000-0000-0000-000000000001","temperature":0.4}`), ModelContextLimits: &runtimev1.ModelContextLimitsV1{ContextWindowTokens: 32000, MaxOutputTokens: 4000}},
		},
	}
	request := validCurrentApplicationStartRequest()
	resolver := &currentApplicationResolverStub{
		adhocTarget:        CurrentAdhocTarget{TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), LLMSettings: json.RawMessage(`{"model_name":"model","model_project_id":"00000000-0000-0000-0000-000000000007"}`), Tools: json.RawMessage(`[]`), ChatHistory: json.RawMessage(`[]`), ConversationMeta: json.RawMessage(`{}`)},
		continuationTarget: CurrentContinuationTarget{ContinuationKind: CurrentContinuationOutputLimit, Kind: CurrentRegenerationAdhoc, TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), QuestionID: request.QuestionID, UserInput: request.UserInput, ThreadID: request.ConversationUUID, ExecutionGeneration: validCurrentRegenerationRequest().RegenerationID, OutputLimitSequence: 1},
	}
	admissions := &currentApplicationAdmissionStub{}
	service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{}, freezer, admissions)
	if err != nil {
		t.Fatal(err)
	}
	service.WithContextPolicy(source)

	if _, err := service.ContinueCurrentAgent(t.Context(), CurrentContinuationRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ConversationUUID: request.ConversationUUID,
		ResponseMessageID: validCurrentRegenerationRequest().ResponseMessageID, Kind: CurrentContinuationOutputLimit,
	}); err != nil {
		t.Fatalf("ContinueCurrentAgent() error = %v", err)
	}
	var llm map[string]any
	if err := json.Unmarshal(admissions.requests[0].Input.GetLlm(), &llm); err != nil {
		t.Fatal(err)
	}
	kwargs := llm["kwargs"].(map[string]any)
	if kwargs["model"] != "model" {
		t.Fatalf("task model = %v, want catalog fallback model", kwargs["model"])
	}
	var sumSettings map[string]any
	if err := json.Unmarshal(admissions.requests[0].Input.GetSummaryModel().GetLlmSettings(), &sumSettings); err != nil {
		t.Fatal(err)
	}
	if sumSettings["model_name"] != "global.openai.gpt-6-luna" || sumSettings["temperature"] != nil {
		t.Fatalf("revalidated summary model = %v", sumSettings)
	}
}
