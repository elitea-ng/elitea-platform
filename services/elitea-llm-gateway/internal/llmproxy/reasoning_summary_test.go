package llmproxy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

type thinkingSummaryCapturingRouter struct {
	*fakeRouter
	lastChatCtx *schemas.BifrostContext
	lastChatReq *schemas.BifrostChatRequest
}

func (c *thinkingSummaryCapturingRouter) ChatCompletionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	c.lastChatCtx = ctx
	c.lastChatReq = req
	return c.fakeRouter.ChatCompletionRequest(ctx, req)
}

func TestThinkingSummaryDefaults_ChatOpenAIResponsesUpgrade(t *testing.T) {
	fake := &thinkingSummaryCapturingRouter{fakeRouter: &fakeRouter{chatResp: &schemas.BifrostChatResponse{ID: "c1"}}}
	h := newTestHandler(fake, nil, nil)

	body := `{
		"model":"openai/gpt-5.2",
		"messages":[{"role":"user","content":"plan and run tool"}],
		"reasoning_effort":"medium",
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}]
	}`
	rec := postJSON(t, h.route(), "/llm/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.lastChatCtx == nil {
		t.Fatal("missing chat ctx")
	}
	if got := fake.lastChatCtx.Value(schemas.BifrostContextKeyChangeRequestType); got != schemas.ResponsesRequest {
		t.Fatalf("BifrostContextKeyChangeRequestType = %v, want %v", got, schemas.ResponsesRequest)
	}
	if fake.lastChatReq == nil || fake.lastChatReq.Params == nil || fake.lastChatReq.Params.Reasoning == nil {
		t.Fatalf("expected reasoning params, got %+v", fake.lastChatReq)
	}
	if got := fake.lastChatReq.Params.Reasoning.Summary; got == nil || *got != "auto" {
		t.Fatalf("reasoning.summary = %v, want auto", got)
	}

	// reasoning_effort=none must NOT force Responses upgrade or summary.
	fake.lastChatCtx = nil
	bodyOff := `{
		"model":"openai/gpt-5.2",
		"messages":[{"role":"user","content":"hi"}],
		"reasoning_effort":"none",
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}]
	}`
	recOff := postJSON(t, h.route(), "/llm/v1/chat/completions", bodyOff)
	if recOff.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recOff.Code, recOff.Body.String())
	}
	if got := fake.lastChatCtx.Value(schemas.BifrostContextKeyChangeRequestType); got != nil {
		t.Fatalf("expected no Responses upgrade when reasoning_effort=none, got %v", got)
	}
}

func TestThinkingSummaryDefaults_GeminiFixedOnIncludesThoughts(t *testing.T) {
	fake := &thinkingSummaryCapturingRouter{fakeRouter: &fakeRouter{chatResp: &schemas.BifrostChatResponse{ID: "g1"}}}
	h := newTestHandler(fake, nil, nil)

	body := `{
		"model":"gemini/gemini-2.5-pro",
		"messages":[{"role":"user","content":"reason carefully"}]
	}`
	rec := postJSON(t, h.route(), "/llm/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.lastChatReq == nil || fake.lastChatReq.Params == nil || fake.lastChatReq.Params.Reasoning == nil {
		t.Fatalf("expected non-nil ChatReasoning for fixed_on gemini thinking model so IncludeThoughts is enabled")
	}
}

func TestThinkingSummaryDefaults_BedrockAdaptiveDisplaySummarized(t *testing.T) {
	fake := &thinkingSummaryCapturingRouter{fakeRouter: &fakeRouter{chatResp: &schemas.BifrostChatResponse{ID: "b1"}}}
	h := newTestHandler(fake, nil, nil)

	body := `{
		"model":"bedrock/anthropic.claude-opus-4-6-v1",
		"messages":[{"role":"user","content":"analyze"}],
		"reasoning_effort":"medium"
	}`
	rec := postJSON(t, h.route(), "/llm/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.lastChatReq == nil || fake.lastChatReq.Params == nil || fake.lastChatReq.Params.Reasoning == nil {
		t.Fatalf("expected reasoning params, got %+v", fake.lastChatReq)
	}
	if got := fake.lastChatReq.Params.Reasoning.Display; got == nil || *got != "summarized" {
		t.Fatalf("bedrock adaptive display = %v, want summarized", got)
	}
}

func TestThinkingSummaryDefaults_ResponsesDefaultsSummaryAuto(t *testing.T) {
	fake := &fakeRouter{respResp: &schemas.BifrostResponsesResponse{
		ID:     strPtr("resp-r1"),
		Object: "response",
		Model:  "gpt-5.2",
		Status: strPtr(schemas.ResponsesResponseStatusCompleted),
	}}
	h := newTestHandler(fake, nil, nil)

	body := `{
		"model":"openai/gpt-5.2",
		"input":"solve step by step",
		"reasoning":{"effort":"medium"}
	}`
	rec := postJSON(t, h.route(), "/llm/v1/responses", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.lastResponsesReq == nil || fake.lastResponsesReq.Params == nil || fake.lastResponsesReq.Params.Reasoning == nil {
		t.Fatalf("expected reasoning params, got %+v", fake.lastResponsesReq)
	}
	if got := fake.lastResponsesReq.Params.Reasoning.Summary; got == nil || *got != "auto" {
		t.Fatalf("responses reasoning.summary = %v, want auto", got)
	}
}

func TestThinkingSummaryDefaults_VLLMGPT5AndDotPrefixedGPT6(t *testing.T) {
	for _, tc := range []struct {
		model       string
		wantSummary bool
	}{
		{model: "gpt-5.4", wantSummary: true},
		{model: "global.openai.gpt-6-luna", wantSummary: true},
		{model: "global.openai.gpt-6-chat", wantSummary: false},
		{model: "gpt-5-chat", wantSummary: false},
	} {
		req := &schemas.BifrostResponsesRequest{
			Provider: schemas.VLLM,
			Model:    tc.model,
			Params: &schemas.ResponsesParameters{
				Reasoning: &schemas.ResponsesParametersReasoning{
					Effort: schemas.Ptr("medium"),
				},
			},
		}
		applyResponsesThinkingSummaryDefaults(req)
		hasSummary := req.Params.Reasoning.Summary != nil && *req.Params.Reasoning.Summary == "auto"
		if hasSummary != tc.wantSummary {
			t.Fatalf("model=%s: summary=%v, wantSummary=%v", tc.model, req.Params.Reasoning.Summary, tc.wantSummary)
		}
	}
}

func TestThinkingSummaryDefaults_UnsetReasoningOnOpenAIResponsesModels(t *testing.T) {
	// 1) /v1/chat/completions with unset reasoning_effort upgrades OpenAI tool-calling request to Responses + summary="auto".
	fake := &thinkingSummaryCapturingRouter{fakeRouter: &fakeRouter{chatResp: &schemas.BifrostChatResponse{ID: "c-unset"}}}
	h := newTestHandler(fake, nil, nil)
	chatBody := `{
		"model":"openai/gpt-5.4",
		"messages":[{"role":"user","content":"use tool"}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}]
	}`
	rec := postJSON(t, h.route(), "/llm/v1/chat/completions", chatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got := fake.lastChatCtx.Value(schemas.BifrostContextKeyChangeRequestType); got != schemas.ResponsesRequest {
		t.Fatalf("BifrostContextKeyChangeRequestType = %v, want %v", got, schemas.ResponsesRequest)
	}
	if fake.lastChatReq == nil || fake.lastChatReq.Params == nil || fake.lastChatReq.Params.Reasoning == nil ||
		fake.lastChatReq.Params.Reasoning.Summary == nil || *fake.lastChatReq.Params.Reasoning.Summary != "auto" {
		t.Fatalf("expected reasoning.summary=auto for unset gpt-5.4 chat, got %+v", fake.lastChatReq)
	}

	// 2) /v1/responses with omitted reasoning defaults reasoning.summary="auto".
	respFake := &fakeRouter{respResp: &schemas.BifrostResponsesResponse{
		ID:     strPtr("resp-unset"),
		Object: "response",
		Model:  "gpt-5.4",
		Status: strPtr(schemas.ResponsesResponseStatusCompleted),
	}}
	hResp := newTestHandler(respFake, nil, nil)
	respBody := `{"model":"openai/gpt-5.4","input":"hello"}`
	recResp := postJSON(t, hResp.route(), "/llm/v1/responses", respBody)
	if recResp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recResp.Code, recResp.Body.String())
	}
	if respFake.lastResponsesReq == nil || respFake.lastResponsesReq.Params == nil || respFake.lastResponsesReq.Params.Reasoning == nil {
		t.Fatalf("expected non-nil reasoning params, got %+v", respFake.lastResponsesReq)
	}
	if got := respFake.lastResponsesReq.Params.Reasoning.Summary; got == nil || *got != "auto" {
		t.Fatalf("responses reasoning.summary = %v, want auto", got)
	}

	// 3) minimal, xhigh, max pass through cleanly on /v1/responses with summary="auto", while none skips summary.
	for _, tc := range []struct {
		effort      string
		wantSummary bool
	}{
		{"minimal", true},
		{"xhigh", true},
		{"max", true},
		{"none", false},
	} {
		req := &schemas.BifrostResponsesRequest{
			Provider: schemas.OpenAI,
			Model:    "gpt-5.4",
			Params: &schemas.ResponsesParameters{
				Reasoning: &schemas.ResponsesParametersReasoning{
					Effort: schemas.Ptr(tc.effort),
				},
			},
		}
		applyResponsesThinkingSummaryDefaults(req)
		hasSummary := req.Params.Reasoning.Summary != nil && *req.Params.Reasoning.Summary == "auto"
		if hasSummary != tc.wantSummary {
			t.Fatalf("effort=%s: summary=%v, wantSummary=%v", tc.effort, req.Params.Reasoning.Summary, tc.wantSummary)
		}
		if req.Params.Reasoning.Effort == nil || *req.Params.Reasoning.Effort != tc.effort {
			t.Fatalf("effort=%s mutated to %v", tc.effort, req.Params.Reasoning.Effort)
		}
	}

	// 4) VLLM models matching gpt-5* with Params.Reasoning == nil do NOT get unexpected ChatReasoning{Summary:"auto"}.
	vllmChat := &schemas.BifrostChatRequest{
		Provider: schemas.VLLM,
		Model:    "gpt-5.4",
		Params:   &schemas.ChatParameters{},
	}
	applyChatThinkingSummaryDefaults(schemas.NewBifrostContext(context.Background(), time.Time{}), vllmChat)
	if vllmChat.Params.Reasoning != nil {
		t.Fatalf("expected nil ChatReasoning for VLLM when Params.Reasoning is nil, got %+v", vllmChat.Params.Reasoning)
	}
	vllmResp := &schemas.BifrostResponsesRequest{
		Provider: schemas.VLLM,
		Model:    "gpt-5.4",
		Params:   &schemas.ResponsesParameters{},
	}
	applyResponsesThinkingSummaryDefaults(vllmResp)
	if vllmResp.Params.Reasoning != nil {
		t.Fatalf("expected nil ResponsesParametersReasoning for VLLM when Params.Reasoning is nil, got %+v", vllmResp.Params.Reasoning)
	}
}
