package llmproxy

// guardrail_slot.go — tool results on the input stage (ADR-0043 decision 4,
// issue #1500).
//
// A detector with `content: tool_results` reads only the tool results of a
// request, and a detector in the `prompt_injection` slot is one of them
// (internal/guardrail/slot.go). This file names the tool-result texts of
// each dialect:
//
//   - Chat: the content of every message with the role `tool` (and the
//     legacy role `function`).
//   - Responses: the output of every function_call_output,
//     custom_tool_call_output and shell call output item.
//   - Messages: the route converts an Anthropic tool_result block to a
//     function_call_output, so the Responses rule applies.
//
// Text completions and embeddings have no tool results.
//
// The texts are the same pointers that chatRequestTexts and
// responsesRequestTexts return, so the input stage marks a part as a tool
// result by pointer identity.
//
// Whether the marks are honoured is the trust decision of the request's
// verified assembler (AssemblerFromContext, ADR-0058 E1.6a #2347): on a
// request a trusted assembler built, a tool-role text is a tool_result part
// and each untrusted envelope in any other text is its own envelope part; on
// any other request every text is the caller's own turn and the claim is a
// verdict label only (internal/guardrail/parts.go).

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// chatToolResultTexts returns the text parts of the tool messages of req.
func chatToolResultTexts(req *schemas.BifrostChatRequest) []*string {
	var out []*string
	for i := range req.Input {
		switch req.Input[i].Role {
		case schemas.ChatMessageRoleTool, "function":
			out = chatMessageContentTexts(req.Input[i].Content, out)
		}
	}
	return out
}

// contextKeyToolNames carries the tool name of each tool-role text of an
// attested chat request (chatToolResultNames).
const contextKeyToolNames schemas.BifrostContextKey = "elitea-attested-tool-names"

// chatToolResultNames names the tool of each text of the tool messages of
// req: the function name of the assistant tool call whose id the message
// answers. A message whose call the request does not hold has no name.
func chatToolResultNames(req *schemas.BifrostChatRequest) map[*string]string {
	calls := map[string]string{}
	for i := range req.Input {
		if a := req.Input[i].ChatAssistantMessage; a != nil {
			for _, c := range a.ToolCalls {
				if c.ID != nil && c.Function.Name != nil {
					calls[*c.ID] = *c.Function.Name
				}
			}
		}
	}
	out := map[*string]string{}
	for i := range req.Input {
		m := req.Input[i]
		if m.Role != schemas.ChatMessageRoleTool || m.ChatToolMessage == nil || m.ToolCallID == nil {
			continue
		}
		name := calls[*m.ToolCallID]
		if name == "" {
			continue
		}
		for _, t := range chatMessageContentTexts(m.Content, nil) {
			out[t] = name
		}
	}
	return out
}

// contextKeySignedKinds carries the signed kind of each text of an attested
// chat request (chatSignedKinds).
const contextKeySignedKinds schemas.BifrostContextKey = "elitea-attested-part-kinds"

// chatSignedKinds gives each text of req the kind the desktop signed for its
// message: kinds holds one kind per message, in order (the signature check
// counted them). A text of a message past the list has no kind, so it is
// the caller's own turn.
func chatSignedKinds(req *schemas.BifrostChatRequest, kinds []string) map[*string]guardrail.PartKind {
	out := map[*string]guardrail.PartKind{}
	for i := range req.Input {
		if i >= len(kinds) {
			break
		}
		for _, t := range chatMessageContentTexts(req.Input[i].Content, nil) {
			out[t] = guardrail.PartKind(kinds[i])
		}
	}
	return out
}

// signedKindsFromContext is the signed kinds an attested chat request put
// on ctx; nil for any other.
func signedKindsFromContext(ctx context.Context) map[*string]guardrail.PartKind {
	kinds, _ := ctx.Value(contextKeySignedKinds).(map[*string]guardrail.PartKind)
	return kinds
}

// toolNamesFromContext is the tool names an attested chat request put on
// ctx; nil for any other.
func toolNamesFromContext(ctx context.Context) map[*string]string {
	names, _ := ctx.Value(contextKeyToolNames).(map[*string]string)
	return names
}

// responsesToolResultTexts returns the output texts of the tool result items
// of req.
func responsesToolResultTexts(req *schemas.BifrostResponsesRequest) []*string {
	var out []*string
	for i := range req.Input {
		out = responsesToolOutputTexts(req.Input[i].ResponsesToolMessage, out)
	}
	return out
}

// checkInputScoped runs the input stage. It classifies the texts into parts
// (tools names the tool-role texts; trusted is the trust decision of the
// verified assembler), runs guardrail.CheckInput and writes the masked
// values back. It returns the refusing verdict, or nil.
// observe, when set (tests), receives the part list.
//
// A request a registered desktop signed (AttestationFromContext, ADR-0058
// E9.11b) is split as a trusted one and marked attested, with the tool name
// of each tool result the request names (toolNamesFromContext).
func checkInputScoped(ctx context.Context, pipe *guardrail.Pipeline, texts, tools []*string, trusted bool, observe func([]guardrail.Part)) *guardrail.Verdict {
	isTool := make(map[*string]bool, len(tools))
	for _, t := range tools {
		isTool[t] = true
	}
	values := make([]string, len(texts))
	marks := make([]bool, len(texts))
	for i, t := range texts {
		values[i] = *t
		marks[i] = isTool[t]
	}
	var in guardrail.InputParts
	if !trusted && AttestationFromContext(ctx).Verified {
		named, signed := toolNamesFromContext(ctx), signedKindsFromContext(ctx)
		names := make([]string, len(texts))
		kinds := make([]guardrail.PartKind, len(texts))
		for i, t := range texts {
			names[i], kinds[i] = named[t], signed[t]
		}
		in = guardrail.SplitInputAttested(values, marks, kinds, names)
	} else {
		in = guardrail.SplitInput(values, marks, trusted)
	}
	if observe != nil {
		observe(in.Parts)
	}
	masked, blocked := pipe.CheckInput(ctx, in.Parts)
	if blocked != nil {
		return blocked
	}
	for i, value := range in.Join(masked) {
		*texts[i] = value
	}
	return nil
}
