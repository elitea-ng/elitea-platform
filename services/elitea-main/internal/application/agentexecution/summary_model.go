package agentexecution

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"math"
	"regexp"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

var summaryReasoningSeriesPattern = regexp.MustCompile(`(^|[/.:_ -])o[134]($|[/.:_ -])`)

// freezeCurrentSummaryModel replaces authored snapshots with catalogue authority.
// An absent selection retains the worker's isolated same-model summarizer.
func (service *CurrentApplicationToolSnapshotService) freezeCurrentSummaryModel(
	projectID objectids.ProjectID,
	catalog configurationapp.CurrentModelCatalogResponse,
	requested map[string]any,
	userDefault map[string]any,
	version map[string]any,
) error {
	delete(version, "summary_model")
	if len(requested) == 0 {
		return nil
	}
	// Stored strategies decode numbers as float64. Normalize through JSON's
	// integer representation before applying the shared model admission rules.
	encodedSelection, encodeErr := json.Marshal(requested)
	var normalized map[string]any
	if encodeErr != nil || decodeCurrentJSON(encodedSelection, &normalized) != nil {
		return UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	requested = normalized
	for key := range requested {
		switch key {
		case "model_name", "model_project_id", "max_tokens", "temperature":
		default:
			return UnsupportedStartRefused(RefusalInvalidSummarySettings)
		}
	}
	name, hasNameStr := requested["model_name"].(string)
	owner, ownerSet := positiveCurrentAgentJSONInteger(requested["model_project_id"])
	if requested["model_name"] != nil && !hasNameStr {
		return UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	if requested["model_project_id"] != nil && !ownerSet {
		return UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	if hasNameStr && name == "" {
		// Incomplete cleared UI selection (e.g. {"model_name":"","model_project_id":1}):
		// check foreign tenant isolation first, then treat model identity as unset.
		if ownerSet && owner != int64(projectID) && owner != int64(service.publicProjectID) {
			return UnsupportedStartRefused(RefusalForeignProject)
		}
		if requested["max_tokens"] == nil && requested["temperature"] == nil {
			if defName, _ := userDefault["model_name"].(string); defName == "" {
				return nil
			}
		}
		owner, ownerSet = 0, false
	} else if name == "" {
		// Output-only settings select the already authorized task model.
		settings, ok := version["llm_settings"].(map[string]any)
		if !ok || requested["model_project_id"] != nil {
			return UnsupportedStartRefused(RefusalInvalidSummarySettings)
		}
		name, _ = settings["model_name"].(string)
		owner, ownerSet = positiveCurrentAgentJSONInteger(settings["model_project_id"])
	}
	selected, fellBack, err := resolveAuthorizedSummaryCatalogItem(
		projectID, service.publicProjectID, catalog, name, objectids.ProjectIDFromInt64(owner), ownerSet, userDefault,
	)
	if err != nil {
		return err
	}
	limits, err := catalogModelLimits(selected)
	if err != nil {
		return err
	}
	output := defaultFrozenModelOutput(limits)
	if value := requested["max_tokens"]; value != nil {
		var ok bool
		output, ok = positiveCurrentAgentJSONInteger(value)
		if !ok || output > math.MaxInt32 {
			return UnsupportedStartRefused(RefusalInvalidSummarySettings)
		}
		if output > int64(limits.MaxOutputTokens) {
			output = int64(limits.MaxOutputTokens)
		}
	}
	var temperature *float64
	if value := requested["temperature"]; value != nil {
		encoded, err := json.Marshal(value)
		var parsed float64
		if err != nil || json.Unmarshal(encoded, &parsed) != nil || parsed < 0 || parsed > 1 {
			return UnsupportedStartRefused(RefusalInvalidSummarySettings)
		}
		temperature = &parsed
	}
	if isSamplingRestrictedSummaryModel(selected.Name) || (fellBack && summaryFallbackRefusesTemperature(selected)) {
		temperature = nil
	}
	model, err := frozenCatalogModel(selected, limits, output, temperature)
	if err != nil {
		return UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	// The control form lets the worker switch thinking off for a summary
	// (ADR-0038 decision 4); a model that declares none keeps its form.
	version["summary_model"] = &runtimev1.SummaryModelSnapshotV1{
		LlmSettings: model.settings, ModelContextLimits: model.limits, ModelReasoning: model.reasoning,
	}
	return nil
}

func resolveAuthorizedSummaryCatalogItem(
	projectID, publicProjectID objectids.ProjectID,
	catalog configurationapp.CurrentModelCatalogResponse,
	name string, owner objectids.ProjectID, ownerSet bool,
	userDefault map[string]any,
) (configurationapp.CurrentModelCatalogItem, bool, error) {
	if name != "" {
		if selected, found := selectCurrentAgentModel(catalog.Items, name, owner, ownerSet, projectID, publicProjectID); found {
			return selected, false, nil
		}
		if ownerSet && owner != objectids.ProjectIDFromInt64(int64(projectID)) && owner != objectids.ProjectIDFromInt64(int64(publicProjectID)) {
			return configurationapp.CurrentModelCatalogItem{}, false, UnsupportedStartRefused(RefusalForeignProject)
		}
	}
	// Check the user's current Settings -> Memory default_summarization model FIRST
	// (if configured & authorized) before falling back to low-tier shared default.
	if defName, _ := userDefault["model_name"].(string); defName != "" {
		defOwner, defOwnerSet := positiveCurrentAgentJSONInteger(userDefault["model_project_id"])
		if !defOwnerSet || defOwner == int64(projectID) || (publicProjectID > 0 && defOwner == int64(publicProjectID)) {
			if selected, found := selectCurrentAgentModel(catalog.Items, defName, objectids.ProjectIDFromInt64(defOwner), defOwnerSet, projectID, publicProjectID); found {
				slog.Warn("summary model not found in authorized catalogue; falling back to user default_summarization",
					"project_id", projectID, "fallback_model", selected.Name, "fallback_project_id", selected.ProjectID)
				return selected, true, nil
			}
		}
	}
	fallback, ok := fallbackLowTierSummaryModel(catalog, projectID, publicProjectID)
	if !ok {
		return configurationapp.CurrentModelCatalogItem{}, false, UnsupportedStartRefused(RefusalModelUnavailable)
	}
	slog.Warn("summary model not found in authorized catalogue; falling back to low-tier default",
		"project_id", projectID, "fallback_model", fallback.Name, "fallback_project_id", fallback.ProjectID)
	return fallback, true, nil
}

func isSamplingRestrictedSummaryModel(modelName string) bool {
	lower := strings.ToLower(strings.TrimSpace(modelName))
	if lower == "" || strings.Contains(lower, "gpt-5-chat") || strings.Contains(lower, "gpt-6-chat") {
		return false
	}
	if summaryReasoningSeriesPattern.MatchString(lower) {
		return true
	}
	for _, token := range []string{
		"gpt-6", "gpt-5",
		"sonnet-5", "sonnet_5", "opus-5", "opus_5",
		"opus-4-7", "opus_4_7", "opus-4.7",
		"opus-4-8", "opus_4_8", "opus-4.8",
		"fable-5", "fable_5", "mythos-5", "mythos_5", "mythos-preview", "mythos_preview",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// summaryFallbackRefusesTemperature reports whether falling back to selected
// must strip an inherited temperature from the retired summary selection.
func summaryFallbackRefusesTemperature(selected configurationapp.CurrentModelCatalogItem) bool {
	if isSamplingRestrictedSummaryModel(selected.Name) {
		return true
	}
	if selected.SupportsReasoning != nil && *selected.SupportsReasoning {
		if control := currentModelReasoningControl(selected); control != configurationapp.ReasoningControlFixedOff {
			return true
		}
	}
	return false
}

// revalidateSummaryModelSnapshot re-checks a frozen summary snapshot against the
// current catalog for Continue and IdleCompaction so retired summary models or
// lowered output limits are resolved before reaching the Worker.
func revalidateSummaryModelSnapshot(
	projectID, publicProjectID objectids.ProjectID,
	catalog configurationapp.CurrentModelCatalogResponse,
	current *runtimev1.SummaryModelSnapshotV1,
	userDefault map[string]any,
) (*runtimev1.SummaryModelSnapshotV1, error) {
	if current == nil {
		return nil, nil
	}
	var settings map[string]any
	if err := decodeCurrentJSON(current.LlmSettings, &settings); err != nil || settings == nil {
		return nil, UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	name, _ := settings["model_name"].(string)
	owner, ownerSet := positiveCurrentAgentJSONInteger(settings["model_project_id"])
	if selected, found := selectCurrentAgentModel(catalog.Items, name, objectids.ProjectIDFromInt64(owner), ownerSet, projectID, publicProjectID); found {
		maxTokens, hasMax := positiveCurrentAgentJSONInteger(settings["max_tokens"])
		needsClamp := hasMax && selected.MaxOutputTokens != nil && *selected.MaxOutputTokens > 0 && maxTokens > int64(*selected.MaxOutputTokens)
		stripTemp := isSamplingRestrictedSummaryModel(selected.Name) && settings["temperature"] != nil
		if !needsClamp && !stripTemp {
			return current, nil
		}
		limits, err := catalogModelLimits(selected)
		if err != nil {
			return nil, err
		}
		output := defaultFrozenModelOutput(limits)
		if hasMax && maxTokens <= math.MaxInt32 {
			output = min(maxTokens, int64(limits.MaxOutputTokens))
		}
		var temperature *float64
		if !isSamplingRestrictedSummaryModel(selected.Name) {
			if value := settings["temperature"]; value != nil {
				encoded, encErr := json.Marshal(value)
				var parsed float64
				if encErr == nil && json.Unmarshal(encoded, &parsed) == nil && parsed >= 0 && parsed <= 1 {
					temperature = &parsed
				}
			}
		}
		model, err := frozenCatalogModel(selected, limits, output, temperature)
		if err != nil {
			return nil, UnsupportedStartRefused(RefusalInvalidSummarySettings)
		}
		return &runtimev1.SummaryModelSnapshotV1{
			LlmSettings: model.settings, ModelContextLimits: model.limits, ModelReasoning: model.reasoning,
		}, nil
	}
	if ownerSet && owner != int64(projectID) && (publicProjectID <= 0 || owner != int64(publicProjectID)) {
		return nil, UnsupportedStartRefused(RefusalForeignProject)
	}
	selected, _, err := resolveAuthorizedSummaryCatalogItem(
		projectID, publicProjectID, catalog, name, objectids.ProjectIDFromInt64(owner), ownerSet, userDefault,
	)
	if err != nil {
		return nil, err
	}
	limits, err := catalogModelLimits(selected)
	if err != nil {
		return nil, err
	}
	output := defaultFrozenModelOutput(limits)
	if maxTokens, ok := positiveCurrentAgentJSONInteger(settings["max_tokens"]); ok && maxTokens <= math.MaxInt32 {
		output = min(maxTokens, int64(limits.MaxOutputTokens))
	}
	var temperature *float64
	if value := settings["temperature"]; value != nil {
		encoded, encErr := json.Marshal(value)
		var parsed float64
		if encErr == nil && json.Unmarshal(encoded, &parsed) == nil && parsed >= 0 && parsed <= 1 {
			temperature = &parsed
		}
	}
	if summaryFallbackRefusesTemperature(selected) {
		temperature = nil
	}
	model, err := frozenCatalogModel(selected, limits, output, temperature)
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidSummarySettings)
	}
	return &runtimev1.SummaryModelSnapshotV1{
		LlmSettings: model.settings, ModelContextLimits: model.limits, ModelReasoning: model.reasoning,
	}, nil
}

func isAuthorizedCatalogModel(item configurationapp.CurrentModelCatalogItem, projectID, publicProjectID objectids.ProjectID) bool {
	if objectids.ProjectIDFromInt64(int64(item.ProjectID)) == projectID {
		return true
	}
	return publicProjectID > 0 && objectids.ProjectIDFromInt64(int64(item.ProjectID)) == publicProjectID && item.Shared
}

// fallbackLowTierSummaryModel selects an authorized public/shared or project low-tier
// model when a previously saved summary model name was retired from the catalogue.
func fallbackLowTierSummaryModel(
	catalog configurationapp.CurrentModelCatalogResponse, projectID, publicProjectID objectids.ProjectID,
) (configurationapp.CurrentModelCatalogItem, bool) {
	if catalog.LowTierDefaultModelName != nil && *catalog.LowTierDefaultModelName != "" {
		var projID objectids.ProjectID
		var projSet bool
		if parsed, ok := positiveCurrentAgentJSONInteger(catalog.LowTierDefaultModelProjectID); ok {
			projID, projSet = objectids.ProjectIDFromInt64(parsed), true
		}
		if !projSet || projID == objectids.ProjectIDFromInt64(int64(projectID)) || (publicProjectID > 0 && projID == objectids.ProjectIDFromInt64(int64(publicProjectID))) {
			if item, ok := selectCurrentAgentModel(
				catalog.Items, *catalog.LowTierDefaultModelName, projID, projSet, projectID, publicProjectID,
			); ok {
				return item, true
			}
		}
	}
	for _, item := range catalog.Items {
		if publicProjectID > 0 && objectids.ProjectIDFromInt64(int64(item.ProjectID)) == publicProjectID && item.Shared &&
			item.LowTier != nil && *item.LowTier {
			return item, true
		}
	}
	for _, item := range catalog.Items {
		if isAuthorizedCatalogModel(item, projectID, publicProjectID) && item.LowTier != nil && *item.LowTier {
			return item, true
		}
	}
	if catalog.DefaultModelName != nil && *catalog.DefaultModelName != "" {
		var projID int64
		var projSet bool
		if catalog.DefaultModelProjectID != nil && *catalog.DefaultModelProjectID > 0 {
			projID, projSet = int64(*catalog.DefaultModelProjectID), true
		}
		if !projSet || projID == int64(projectID) || (publicProjectID > 0 && projID == int64(publicProjectID)) {
			if item, ok := selectCurrentAgentModel(
				catalog.Items, *catalog.DefaultModelName, objectids.ProjectIDFromInt64(projID), projSet, projectID, publicProjectID,
			); ok {
				return item, true
			}
		}
	}
	for _, item := range catalog.Items {
		if isAuthorizedCatalogModel(item, projectID, publicProjectID) {
			return item, true
		}
	}
	return configurationapp.CurrentModelCatalogItem{}, false
}

// frozenModel is a catalogue model in the shape the worker's
// SummaryModelProfile::admit reads: the summary model and every sub-agent
// model (#1936) are built by frozenCatalogModel, so the two cannot drift.
type frozenModel struct {
	settings  json.RawMessage
	limits    *runtimev1.ModelContextLimitsV1
	reasoning *runtimev1.ModelReasoningV1
}

// frozenModelDefaultOutputCap is the output cap of a frozen summary or
// sub-agent model when the model allows more and nothing asks otherwise.
const frozenModelDefaultOutputCap = 8192

// catalogModelLimits freezes a catalogue model's context limits.
func catalogModelLimits(selected configurationapp.CurrentModelCatalogItem) (*runtimev1.ModelContextLimitsV1, error) {
	limitsVersion := map[string]any{}
	if err := freezeCurrentModelContextLimits(limitsVersion, selected); err != nil {
		return nil, err
	}
	limits, err := currentFrozenModelContextLimits(limitsVersion)
	if err != nil {
		return nil, err
	}
	if limits == nil {
		return nil, unsupportedStart("the model declares no context limits")
	}
	return limits, nil
}

// defaultFrozenModelOutput is min(frozenModelDefaultOutputCap, the model's
// output limit).
func defaultFrozenModelOutput(limits *runtimev1.ModelContextLimitsV1) int64 {
	return min(int64(frozenModelDefaultOutputCap), int64(limits.MaxOutputTokens))
}

// frozenCatalogModel builds the frozen shape. A nil temperature is written
// as null: the key must exist (see resolveCurrentAgentModel).
func frozenCatalogModel(
	selected configurationapp.CurrentModelCatalogItem, limits *runtimev1.ModelContextLimitsV1,
	maxTokens int64, temperature *float64,
) (frozenModel, error) {
	settings := map[string]any{
		"model_name": selected.Name, "model_project_id": selected.ProjectID,
		"max_tokens": maxTokens, "openai_compatible": selected.OpenAICompatible != nil && *selected.OpenAICompatible,
		"temperature": nil,
	}
	if temperature != nil {
		settings["temperature"] = *temperature
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return frozenModel{}, err
	}
	return frozenModel{settings: encoded, limits: limits, reasoning: currentModelReasoningSnapshot(selected)}, nil
}

// validFrozenModel is the check both frozen-model readers apply to what the
// freeze wrote.
func validFrozenModel(settings json.RawMessage, limits *runtimev1.ModelContextLimitsV1) bool {
	return limits != nil && validJSONObject(settings)
}

// currentFrozenSummaryModel only reads the output of the authorized freezer.
func currentFrozenSummaryModel(version map[string]any) (*runtimev1.SummaryModelSnapshotV1, error) {
	value, exists := version["summary_model"]
	if !exists {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalModelSnapshotInvalid)
	}
	var snapshot runtimev1.SummaryModelSnapshotV1
	if json.Unmarshal(encoded, &snapshot) != nil || !validFrozenModel(snapshot.LlmSettings, snapshot.ModelContextLimits) {
		return nil, UnsupportedStartRefused(RefusalModelSnapshotInvalid)
	}
	return &snapshot, nil
}
