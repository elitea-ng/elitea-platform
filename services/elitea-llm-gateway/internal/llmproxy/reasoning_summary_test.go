package llmproxy

import (
	"net/http"
	"testing"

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
