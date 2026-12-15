package llmproxy

import (
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

func stripProviderNamespace(lower string) string {
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		lower = lower[idx+1:]
	}
	for _, prefix := range []string{"gpt-5", "gpt-6", "o1", "o3", "o4"} {
		if idx := strings.Index(lower, "."+prefix); idx >= 0 {
			return lower[idx+1:]
		}
	}
	return lower
}

func isOpenAIResponsesReasoningModel(provider schemas.ModelProvider, model string) bool {
	if provider != schemas.OpenAI && provider != schemas.Azure && provider != schemas.VLLM {
		return false
	}
	lower := stripProviderNamespace(strings.ToLower(strings.TrimSpace(model)))
	if strings.Contains(lower, "gpt-5-chat") || strings.Contains(lower, "gpt-6-chat") {
		return false
	}
	return strings.HasPrefix(lower, "gpt-5") ||
		strings.HasPrefix(lower, "gpt-6") ||
		strings.HasPrefix(lower, "o1") ||
		strings.HasPrefix(lower, "o3") ||
		strings.HasPrefix(lower, "o4")
}

func isGeminiThinkingModel(provider schemas.ModelProvider, model string) bool {
	if provider != schemas.Gemini && provider != schemas.Vertex {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		lower = lower[idx+1:]
	}
	return strings.Contains(lower, "gemini-2.5") ||
		strings.Contains(lower, "gemini-3") ||
		strings.Contains(lower, "-thinking")
}

func isAdaptiveClaudeModel(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	for _, pat := range []string{
		"opus-4-6", "opus_4_6", "opus-4.6",
		"opus-4-7", "opus_4_7", "opus-4.7",
		"opus-4-8", "opus_4_8", "opus-4.8",
		"sonnet-4-6", "sonnet_4_6", "sonnet-4.6",
		"opus-5", "opus_5", "sonnet-5", "sonnet_5", "fable-5", "fable_5",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func reasoningActive(effort *string, enabled *bool) bool {
	if enabled != nil && !*enabled {
		return false
	}
	if effort != nil && (strings.EqualFold(*effort, "none") || strings.EqualFold(*effort, "off") || strings.EqualFold(*effort, "disabled")) {
		return false
	}
	return true
}

// applyChatThinkingSummaryDefaults ensures thinking-capable models emit
// intermediate thought summaries on tool-calling / orchestrator chat turns:
//   - OpenAI GPT-5.x / o-series turns (including unset reasoning_effort) route
//     tool-calling turns through Bifrost's Responses adapter with
//     reasoning.summary="auto" unless reasoning is explicitly disabled.
//   - Gemini thinking models (including fixed_on variants that omit reasoning)
//     receive an empty ChatReasoning struct so Bifrost enables IncludeThoughts.
//   - Anthropic / Bedrock adaptive Claude models default display="summarized".
func applyChatThinkingSummaryDefaults(ctx *schemas.BifrostContext, bifReq *schemas.BifrostChatRequest) {
	if bifReq == nil {
		return
	}
	if isOpenAIResponsesReasoningModel(bifReq.Provider, bifReq.Model) {
		isDirectOpenAIOrAzure := bifReq.Provider == schemas.OpenAI || bifReq.Provider == schemas.Azure
		hasExistingReasoning := bifReq.Params != nil && bifReq.Params.Reasoning != nil
		if !isDirectOpenAIOrAzure && !hasExistingReasoning {
			return
		}
		var effort *string
		var enabled *bool
		if hasExistingReasoning {
			effort = bifReq.Params.Reasoning.Effort
			enabled = bifReq.Params.Reasoning.Enabled
		}
		if reasoningActive(effort, enabled) {
			willUpgradeToResponses := isDirectOpenAIOrAzure &&
				bifReq.Params != nil && len(bifReq.Params.Tools) > 0 &&
				ctx != nil && ctx.Value(schemas.BifrostContextKeyChangeRequestType) == nil
			if willUpgradeToResponses {
				ctx.SetValue(schemas.BifrostContextKeyChangeRequestType, schemas.ResponsesRequest)
			}
			if hasExistingReasoning || willUpgradeToResponses {
				if bifReq.Params == nil {
					bifReq.Params = &schemas.ChatParameters{}
				}
				if bifReq.Params.Reasoning == nil {
					bifReq.Params.Reasoning = &schemas.ChatReasoning{}
				}
				if bifReq.Params.Reasoning.Summary == nil {
					bifReq.Params.Reasoning.Summary = schemas.Ptr("auto")
				}
			}
		}
		return
	}
	if isGeminiThinkingModel(bifReq.Provider, bifReq.Model) {
		if bifReq.Params == nil {
			bifReq.Params = &schemas.ChatParameters{}
		}
		if bifReq.Params.Reasoning == nil {
			bifReq.Params.Reasoning = &schemas.ChatReasoning{}
		}
		return
	}
	if (bifReq.Provider == schemas.Anthropic || bifReq.Provider == schemas.Bedrock) &&
		bifReq.Params != nil && bifReq.Params.Reasoning != nil &&
		reasoningActive(bifReq.Params.Reasoning.Effort, bifReq.Params.Reasoning.Enabled) &&
		bifReq.Params.Reasoning.Display == nil &&
		isAdaptiveClaudeModel(bifReq.Model) {
		bifReq.Params.Reasoning.Display = schemas.Ptr("summarized")
	}
}

func applyResponsesThinkingSummaryDefaults(bifReq *schemas.BifrostResponsesRequest) {
	if bifReq == nil {
		return
	}
	if isGeminiThinkingModel(bifReq.Provider, bifReq.Model) {
		if bifReq.Params == nil {
			bifReq.Params = &schemas.ResponsesParameters{}
		}
		if bifReq.Params.Reasoning == nil {
			bifReq.Params.Reasoning = &schemas.ResponsesParametersReasoning{
				Summary: schemas.Ptr("auto"),
			}
		} else if reasoningActive(bifReq.Params.Reasoning.Effort, nil) && bifReq.Params.Reasoning.Summary == nil {
			bifReq.Params.Reasoning.Summary = schemas.Ptr("auto")
		}
		return
	}
	if isOpenAIResponsesReasoningModel(bifReq.Provider, bifReq.Model) {
		isDirectOpenAIOrAzure := bifReq.Provider == schemas.OpenAI || bifReq.Provider == schemas.Azure
		if bifReq.Params == nil || bifReq.Params.Reasoning == nil {
			if !isDirectOpenAIOrAzure {
				return
			}
			if bifReq.Params == nil {
				bifReq.Params = &schemas.ResponsesParameters{}
			}
			bifReq.Params.Reasoning = &schemas.ResponsesParametersReasoning{
				Summary: schemas.Ptr("auto"),
			}
			return
		}
		if reasoningActive(bifReq.Params.Reasoning.Effort, nil) && bifReq.Params.Reasoning.Summary == nil {
			bifReq.Params.Reasoning.Summary = schemas.Ptr("auto")
		}
		return
	}
	if (bifReq.Provider == schemas.Anthropic || bifReq.Provider == schemas.Bedrock) &&
		bifReq.Params != nil && bifReq.Params.Reasoning != nil &&
		reasoningActive(bifReq.Params.Reasoning.Effort, nil) &&
		bifReq.Params.Reasoning.Summary == nil {
		bifReq.Params.Reasoning.Summary = schemas.Ptr("auto")
	}
}
