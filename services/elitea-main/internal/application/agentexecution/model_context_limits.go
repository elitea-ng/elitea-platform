package agentexecution

import (
	"encoding/json"
	"math"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// currentModelSupportsVisionKey names the catalogue's "this model can see
// images" flag in the frozen version (#4229). A worker reads it from
// version_details: `read_file` shows an image to a model that can see one and
// says why when it cannot. It is a key of the version, not the input's
// `supports_vision` field, which a worker from before this change refuses.
const currentModelSupportsVisionKey = "supports_vision"

// freezeCurrentModelContextLimits replaces any authored limits with the
// authorized catalogue values. It never changes the saved configuration.
func freezeCurrentModelContextLimits(version map[string]any, model configurationapp.CurrentModelCatalogItem) error {
	limits := &runtimev1.ModelContextLimitsV1{}
	read := func(value *int, fallback uint32) (uint32, error) {
		if value == nil {
			return fallback, nil
		}
		tokens := int64(*value)
		if tokens <= 0 || tokens > math.MaxUint32 {
			return 0, unsupportedStart("the model catalogue has an invalid context or output limit")
		}
		return uint32(tokens), nil
	}
	var err error
	limits.ContextWindowTokens, err = read(model.ContextWindow, configurationapp.DefaultLLMContextWindow)
	if err != nil {
		return err
	}
	limits.MaxOutputTokens, err = read(model.MaxOutputTokens, configurationapp.DefaultLLMMaxOutputTokens)
	if err != nil {
		return err
	}
	if model.MaxInputTokens != nil {
		input, readErr := read(model.MaxInputTokens, 0)
		if readErr != nil {
			return readErr
		}
		limits.MaxInputTokens = &input
	}
	// "Tools in requests" of the model (ADR-0073): Send all is true, Automatic
	// is the zero value. It is read here, when the run starts, so a change
	// holds from the next run.
	limits.SendAllTools = model.ToolsInRequests != nil && *model.ToolsInRequests == configurationapp.ToolsInRequestsSendAll
	limits.ContextWindowFallback = model.ContextWindowFallback || model.ContextWindow == nil
	limits.MaxOutputFallback = model.MaxOutputFallback || model.MaxOutputTokens == nil
	if limits.MaxOutputTokens >= limits.ContextWindowTokens {
		return unsupportedStart("the model output limit leaves no input context")
	}
	version["model_context_limits"] = limits
	// The catalogue reads an unset flag as true (normalizeCurrentModelItem).
	version[currentModelSupportsVisionKey] = model.SupportsVision == nil || *model.SupportsVision
	return nil
}

func currentFrozenModelContextLimits(version map[string]any) (*runtimev1.ModelContextLimitsV1, error) {
	value, exists := version["model_context_limits"]
	if !exists {
		return nil, nil // Previously frozen inputs remain readable.
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalModelSnapshotInvalid)
	}
	var limits runtimev1.ModelContextLimitsV1
	if json.Unmarshal(raw, &limits) != nil || limits.ContextWindowTokens == 0 ||
		limits.MaxOutputTokens == 0 || limits.MaxOutputTokens >= limits.ContextWindowTokens ||
		(limits.MaxInputTokens != nil && *limits.MaxInputTokens == 0) {
		return nil, UnsupportedStartRefused(RefusalModelSnapshotInvalid)
	}
	return &limits, nil
}

// WithoutResolvedModel takes the model that the freeze resolved out of a version.
// A nested agent without a model of its own runs on the model of its caller; a
// toolkit that a chat starts (ADR-0080) always does.
func WithoutResolvedModel(frozen json.RawMessage) (json.RawMessage, error) {
	var version map[string]json.RawMessage
	if err := json.Unmarshal(frozen, &version); err != nil || version == nil {
		return nil, unsupportedStart("the frozen version is not an object")
	}
	for _, key := range []string{currentModelReasoningKey, "model_context_limits", currentModelSupportsVisionKey, "model_fallback"} {
		delete(version, key)
	}
	version["llm_settings"] = json.RawMessage(`{}`)
	return json.Marshal(version)
}
