package agentexecution

import (
	"context"
	"encoding/json"
	"errors"

	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"google.golang.org/protobuf/proto"
)

func summaryFreezer(t *testing.T) (*CurrentApplicationToolSnapshotService, *currentAgentModelCatalogStub) {
	t.Helper()
	models := currentAgentModelCatalogForTest(true)
	compatible, reasoning := false, false
	models.response.Items = append(models.response.Items, configurationapp.CurrentModelCatalogItem{
		Name: "claude-summary", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, OpenAICompatible: &compatible, SupportsReasoning: &reasoning,
		ContextWindow: ptrModelLimit(32000), MaxOutputTokens: ptrModelLimit(4000), MaxInputTokens: ptrModelLimit(28000),
	})
	service, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, models,
		&currentAgentGuardrailStub{}, &currentProjectContextStub{}, objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	return service, models
}

func summaryFreezeRequest(settings map[string]any) CurrentApplicationVersionFreezeRequest {
	return CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), SummaryLLMSettings: settings,
		VersionDetails: json.RawMessage(`{"agent_type":"agent","llm_settings":{"model_name":"model"},"tools":[],"summary_model":{"llm_settings":"forged","model_context_limits":{"context_window_tokens":999999999}}}`),
	}
}

func TestSummaryModelFreezesAuthorizedCatalogueAndReachesBothInputBuilders(t *testing.T) {
	service, models := summaryFreezer(t)
	raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
		"model_name": "claude-summary", "model_project_id": "00000000-0000-0000-0000-000000000001", "max_tokens": 512, "temperature": 0.25,
	}))
	if err != nil {
		t.Fatal(err)
	}
	version, err := decodeCurrentApplicationVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := currentFrozenSummaryModel(version)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
		t.Fatal(err)
	}
	if settings["model_name"] != "claude-summary" || settings["model_project_id"] != objectids.ProjectIDFromTestNumber(1).String() ||
		settings["max_tokens"] != float64(512) || settings["openai_compatible"] != false || settings["temperature"] != 0.25 {
		t.Fatalf("unexpected frozen summary settings: %v", settings)
	}
	if summary.ModelContextLimits.ContextWindowTokens != 32000 || summary.ModelContextLimits.MaxOutputTokens != 4000 || summary.ModelContextLimits.ContextWindowFallback {
		t.Fatalf("summary limits lost catalogue authority: %v", summary.ModelContextLimits)
	}
	if summary.ModelContextLimits.GetMaxInputTokens() != 28000 {
		t.Fatal("summary model lost its separate input ceiling")
	}
	for _, query := range models.queries {
		if query.ProjectID != objectids.ProjectIDFromTestNumber(7) || query.PublicProjectID != objectids.ProjectIDFromTestNumber(1) || !query.IncludeShared {
			t.Fatalf("wrong catalogue scope: %+v", query)
		}
	}
	application, err := currentApplicationInput(validCurrentApplicationStartRequest(), CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), VersionDetails: raw, Variables: json.RawMessage(`[]`),
		ChatHistory: json.RawMessage(`[]`), InternalTools: json.RawMessage(`[]`),
	}, json.RawMessage(`{}`), nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	adhoc, err := currentAdhocInput(validCurrentAdhocStartRequest(), CurrentAdhocTarget{
		ConversationMeta: json.RawMessage(`{}`), ChatHistory: json.RawMessage(`[]`),
	}, raw, json.RawMessage(`{}`), nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []*runtimev1.AgentExecutionInputV1{application, adhoc} {
		wire, err := proto.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		var restored runtimev1.AgentExecutionInputV1
		if err := proto.Unmarshal(wire, &restored); err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(summary, restored.SummaryModel) {
			t.Fatal("summary snapshot changed at dispatch")
		}
		if proto.Equal(restored.ModelContextLimits, restored.SummaryModel.ModelContextLimits) {
			t.Fatal("task and summary limits were conflated")
		}
	}
}

func TestSummaryModelRejectsInvalidAndForeignSelections(t *testing.T) {
	for _, selection := range []map[string]any{
		{"model_name": "claude-summary", "model_project_id": "00000000-0000-0000-0000-000000000099"},
		{"model_name": "claude-summary", "model_project_id": "00000000-0000-0000-0000-000000000000"},
		{"model_name": 42}, {"model_project_id": "00000000-0000-0000-0000-000000000001"},
		{"model_name": "claude-summary", "max_tokens": -1},
		{"model_name": "claude-summary", "max_tokens": 0},
		{"model_name": "claude-summary", "max_tokens": 1.5},
		{"model_name": "claude-summary", "temperature": "0.5"},
		{"model_name": "claude-summary", "temperature": 2},
		{"model_name": "claude-summary", "openai_compatible": true},
		{"model_name": "claude-summary", "api_key": "must-not-be-accepted"},
	} {
		service, models := summaryFreezer(t)
		name, project := "model", objectids.ProjectIDFromTestNumber(7)
		models.response.DefaultModelName, models.response.DefaultModelProjectID = &name, &project
		if _, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(selection)); err == nil {
			t.Fatalf("accepted invalid summary selection: %v", selection)
		}
	}
}

func TestSummaryModelFallsBackToAuthorizedLowTierWhenModelRetired(t *testing.T) {
	service, models := summaryFreezer(t)
	lowTier := true
	models.response.Items = append(models.response.Items, configurationapp.CurrentModelCatalogItem{
		Name: "global.openai.gpt-6-luna", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, LowTier: &lowTier,
		ContextWindow: ptrModelLimit(64000), MaxOutputTokens: ptrModelLimit(8192),
	})
	raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
		"model_name": "eu.anthropic.claude-haiku-4-5-20251001-v1:0", "model_project_id": "00000000-0000-0000-0000-000000000001", "max_tokens": 1024,
	}))
	if err != nil {
		t.Fatalf("expected retired summary model to fall back cleanly, got err=%v", err)
	}
	version, err := decodeCurrentApplicationVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := currentFrozenSummaryModel(version)
	if err != nil || summary == nil {
		t.Fatalf("expected frozen fallback summary model, summary=%v err=%v", summary, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
		t.Fatal(err)
	}
	if settings["model_name"] != "global.openai.gpt-6-luna" || settings["model_project_id"] != objectids.ProjectIDFromTestNumber(1).String() {
		t.Fatalf("fallback summary settings = %v, want global.openai.gpt-6-luna in project 1", settings)
	}

	// Empty catalogue leaves no authorized fallback and returns RefusalModelUnavailable.
	emptyCatalog := currentAgentModelCatalogForTest(false)
	emptyCatalog.response.Items = nil
	emptySvc, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, emptyCatalog,
		&currentAgentGuardrailStub{}, &currentProjectContextStub{}, objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = emptySvc.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
		"model_name": "eu.anthropic.claude-haiku-4-5-20251001-v1:0",
	}))
	if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalModelUnavailable)) {
		t.Fatalf("expected RefusalModelUnavailable sentence in UnsupportedReasons(err), got err=%v reasons=%v", err, UnsupportedReasons(err))
	}
}

func TestSummaryModelDropsForgedSnapshotsAndSupportsOutputOnlySelection(t *testing.T) {
	for _, settings := range []map[string]any{nil, {}, {"max_tokens": 1000}} {
		service, _ := summaryFreezer(t)
		raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(settings))
		if err != nil {
			t.Fatal(err)
		}
		version, err := decodeCurrentApplicationVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := currentFrozenSummaryModel(version)
		if err != nil {
			t.Fatal(err)
		}
		if len(settings) == 0 {
			if summary != nil {
				t.Fatal("an authored snapshot survived without an authorized selection")
			}
		} else {
			var selected map[string]any
			if err := json.Unmarshal(summary.LlmSettings, &selected); err != nil {
				t.Fatal(err)
			}
			if selected["model_name"] != "model" || selected["max_tokens"] != float64(1000) {
				t.Fatal("output-only selection did not retain the task model")
			}
		}
	}
	service, _ := summaryFreezer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.FreezeCurrentApplicationVersion(ctx, summaryFreezeRequest(map[string]any{"model_name": "claude-summary"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestSummarySamplingDoesNotEnableModelReasoning(t *testing.T) {
	service, models := summaryFreezer(t)
	supported := true
	models.response.Items[1].SupportsReasoning = &supported
	raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
		"model_name": "claude-summary", "temperature": 0.25,
	}))
	if err != nil {
		t.Fatal(err)
	}
	version, err := decodeCurrentApplicationVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := currentFrozenSummaryModel(version)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
		t.Fatal(err)
	}
	if settings["temperature"] != 0.25 || settings["max_tokens"] != float64(4000) {
		t.Fatal("summary controls lost the selected model's bounds")
	}
	if _, present := settings["reasoning_effort"]; present {
		t.Fatal("model reasoning support enabled reasoning implicitly")
	}
}

func TestSummaryModelResilienceFallbackClampingAndTenantIsolation(t *testing.T) {
	t.Run("clamps max_tokens above lowered catalog MaxOutputTokens on non-fallback model", func(t *testing.T) {
		service, _ := summaryFreezer(t)
		raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "claude-summary", "model_project_id": "00000000-0000-0000-0000-000000000001", "max_tokens": 4001,
		}))
		if err != nil {
			t.Fatalf("expected lowered catalog limit to clamp, got err=%v", err)
		}
		version, err := decodeCurrentApplicationVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := currentFrozenSummaryModel(version)
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["max_tokens"] != float64(4000) {
			t.Fatalf("max_tokens = %v, want clamped 4000", settings["max_tokens"])
		}
	})

	t.Run("treats incomplete empty model_name with model_project_id as unset while blocking foreign project", func(t *testing.T) {
		service, _ := summaryFreezer(t)
		raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "", "model_project_id": "00000000-0000-0000-0000-000000000001",
		}))
		if err != nil {
			t.Fatalf("expected incomplete empty selection to fall back/unset, got err=%v", err)
		}
		version, err := decodeCurrentApplicationVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := currentFrozenSummaryModel(version)
		if err != nil || summary != nil {
			t.Fatalf("expected same-model nil summary snapshot, got summary=%v err=%v", summary, err)
		}

		_, err = service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "", "model_project_id": "00000000-0000-0000-0000-000000000099",
		}))
		if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalForeignProject)) {
			t.Fatalf("expected RefusalForeignProject for foreign project id, got err=%v reasons=%v", err, UnsupportedReasons(err))
		}
	})

	t.Run("prefers authorized user default_summarization before low-tier fallback and strips temperature on reasoning/sampling-restricted fallback", func(t *testing.T) {
		service, models := summaryFreezer(t)
		lowTier := true
		reasoning := true
		models.response.Items = append(models.response.Items,
			configurationapp.CurrentModelCatalogItem{
				Name: "global.openai.gpt-6-luna", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, LowTier: &lowTier,
				ContextWindow: ptrModelLimit(64000), MaxOutputTokens: ptrModelLimit(8192),
			},
			configurationapp.CurrentModelCatalogItem{
				Name: "claude-sonnet-5", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, SupportsReasoning: &reasoning,
				ContextWindow: ptrModelLimit(128000), MaxOutputTokens: ptrModelLimit(8192),
			},
		)
		req := summaryFreezeRequest(map[string]any{
			"model_name": "retired-summary", "model_project_id": "00000000-0000-0000-0000-000000000001", "temperature": 0.4,
		})
		req.DefaultSummaryLLMSettings = map[string]any{
			"model_name": "claude-sonnet-5", "model_project_id": "00000000-0000-0000-0000-000000000001",
		}
		raw, err := service.FreezeCurrentApplicationVersion(context.Background(), req)
		if err != nil {
			t.Fatalf("expected fallback to user default_summarization, got err=%v", err)
		}
		version, err := decodeCurrentApplicationVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := currentFrozenSummaryModel(version)
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["model_name"] != "claude-sonnet-5" {
			t.Fatalf("fallback model = %v, want claude-sonnet-5 from user default_summarization", settings["model_name"])
		}
		if settings["temperature"] != nil {
			t.Fatalf("expected explicit temperature stripped on sampling-restricted fallback, got %v", settings["temperature"])
		}

		// Foreign default_summarization must not cross tenants; falls back to authorized low-tier shared model.
		req.DefaultSummaryLLMSettings = map[string]any{
			"model_name": "claude-sonnet-5", "model_project_id": "00000000-0000-0000-0000-000000000099",
		}
		raw2, err := service.FreezeCurrentApplicationVersion(context.Background(), req)
		if err != nil {
			t.Fatalf("expected low-tier fallback when user default is foreign, got err=%v", err)
		}
		version2, err := decodeCurrentApplicationVersion(raw2)
		if err != nil {
			t.Fatal(err)
		}
		summary2, err := currentFrozenSummaryModel(version2)
		if err != nil {
			t.Fatal(err)
		}
		var settings2 map[string]any
		if err := json.Unmarshal(summary2.LlmSettings, &settings2); err != nil {
			t.Fatal(err)
		}
		if settings2["model_name"] != "global.openai.gpt-6-luna" {
			t.Fatalf("expected low-tier fallback global.openai.gpt-6-luna, got %v", settings2["model_name"])
		}
		if settings2["temperature"] != nil {
			t.Fatalf("expected temperature stripped on gpt-6 fallback, got %v", settings2["temperature"])
		}
	})

	t.Run("foreign summary model_project_id emits typed RefusalForeignProject", func(t *testing.T) {
		service, _ := summaryFreezer(t)
		_, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "claude-summary", "model_project_id": "00000000-0000-0000-0000-000000000099",
		}))
		if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalForeignProject)) {
			t.Fatalf("expected RefusalForeignProject, got err=%v reasons=%v", err, UnsupportedReasons(err))
		}
	})

	t.Run("invalid non-positive model_project_id with empty model_name emits RefusalInvalidSummarySettings", func(t *testing.T) {
		service, _ := summaryFreezer(t)
		_, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "", "model_project_id": "00000000-0000-0000-0000-000000000000",
		}))
		if !slices.Contains(UnsupportedReasons(err), StartRefusalSentence(RefusalInvalidSummarySettings)) {
			t.Fatalf("expected RefusalInvalidSummarySettings, got err=%v reasons=%v", err, UnsupportedReasons(err))
		}
	})

	t.Run("sampling-restricted detection anchors o1/o3/o4 and strips temperature unconditionally", func(t *testing.T) {
		for _, unrestricted := range []string{"gpt-4o-pro1", "audio3-preview", "turbo4-fast", "gpt-5-chat"} {
			if isSamplingRestrictedSummaryModel(unrestricted) {
				t.Fatalf("model %q falsely matched sampling restriction", unrestricted)
			}
		}
		for _, restricted := range []string{"o1", "o3-mini", "openai/o4-mini", "azure.o3-pro", "claude-sonnet-5", "global.openai.gpt-6-luna"} {
			if !isSamplingRestrictedSummaryModel(restricted) {
				t.Fatalf("model %q failed to match sampling restriction", restricted)
			}
		}

		// Live sampling-restricted summary model (!fellBack) must also strip temperature.
		service, models := summaryFreezer(t)
		models.response.Items = append(models.response.Items, configurationapp.CurrentModelCatalogItem{
			Name: "claude-sonnet-5", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true,
			ContextWindow: ptrModelLimit(64000), MaxOutputTokens: ptrModelLimit(8192),
		})
		raw, err := service.FreezeCurrentApplicationVersion(context.Background(), summaryFreezeRequest(map[string]any{
			"model_name": "claude-sonnet-5", "model_project_id": "00000000-0000-0000-0000-000000000001", "temperature": 0.4,
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		version, err := decodeCurrentApplicationVersion(raw)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := currentFrozenSummaryModel(version)
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(summary.LlmSettings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["temperature"] != nil {
			t.Fatalf("expected temperature stripped on non-fallback sampling-restricted summary model, got %v", settings["temperature"])
		}

		// revalidateSummaryModelSnapshot must strip temperature even when max_tokens is within limit.
		catalog := configurationapp.CurrentModelCatalogResponse{
			Items: []configurationapp.CurrentModelCatalogItem{{
				Name: "claude-sonnet-5", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true,
				ContextWindow: ptrModelLimit(64000), MaxOutputTokens: ptrModelLimit(8192),
			}},
		}
		revalidated, err := revalidateSummaryModelSnapshot(objectids.ProjectIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(1), catalog, &runtimev1.SummaryModelSnapshotV1{
			LlmSettings:        []byte(`{"model_name":"claude-sonnet-5","model_project_id":"00000000-0000-0000-0000-000000000001","max_tokens":4096,"temperature":0.5}`),
			ModelContextLimits: &runtimev1.ModelContextLimitsV1{ContextWindowTokens: 64000, MaxOutputTokens: 8192},
		}, nil)
		if err != nil {
			t.Fatalf("revalidateSummaryModelSnapshot error = %v", err)
		}
		var revSettings map[string]any
		if err := json.Unmarshal(revalidated.LlmSettings, &revSettings); err != nil {
			t.Fatal(err)
		}
		if revSettings["temperature"] != nil {
			t.Fatalf("expected temperature stripped during summary snapshot revalidation, got %v", revSettings["temperature"])
		}
	})
}
