package llmproxy

import (
	"net/http"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

// firstTokenObservations sums gateway_first_token_seconds over every
// provider series.
func firstTokenObservations() uint64 {
	var n uint64
	for _, p := range append(append([]string(nil), metrics.Providers...), metrics.Other) {
		n += metrics.FirstToken.Count(p)
	}
	return n
}

// ADR-0058 E8.22 (#2694): time to first token is recorded once for a
// streamed response, at the first content chunk written to the caller, and
// not at all for a buffered one.
func TestFirstTokenIsRecordedForAStreamAndNotForABufferedResponse(t *testing.T) {
	t.Run("streamed", func(t *testing.T) {
		chunks := newChunkChan(guardChatDelta("Hel", false), guardChatDelta("lo", false), guardChatDelta("!", true))
		h := newTestHandler(&fakeRouter{streamChan: chunks}, nil, nil)
		before := firstTokenObservations()
		rec := postJSON(t, requestlog.Middleware(nil)(h.route()), "/llm/v1/chat/completions",
			`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
		}
		if got := firstTokenObservations() - before; got != 1 {
			t.Fatalf("a stream of three content chunks recorded %d first tokens, want 1", got)
		}
	})
	t.Run("stream with no content", func(t *testing.T) {
		// Role-only chunks carry no content: no first token was written.
		chunks := newChunkChan(&schemas.BifrostStreamChunk{BifrostChatResponse: &schemas.BifrostChatResponse{ID: "c1", Object: "chat.completion.chunk"}})
		h := newTestHandler(&fakeRouter{streamChan: chunks}, nil, nil)
		before := firstTokenObservations()
		postJSON(t, requestlog.Middleware(nil)(h.route()), "/llm/v1/chat/completions",
			`{"model":"openai/gpt-4o","messages":[],"stream":true}`)
		if got := firstTokenObservations() - before; got != 0 {
			t.Fatalf("a stream with no content recorded %d first tokens", got)
		}
	})
	t.Run("buffered", func(t *testing.T) {
		content := "hello"
		resp := &schemas.BifrostChatResponse{ID: "cmpl-1", Model: "gpt-4o", Choices: []schemas.BifrostResponseChoice{{
			ChatNonStreamResponseChoice: &schemas.ChatNonStreamResponseChoice{Message: &schemas.ChatMessage{
				Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: &content},
			}},
		}}}
		h := newTestHandler(&fakeRouter{chatResp: resp}, nil, nil)
		before := firstTokenObservations()
		rec := postJSON(t, requestlog.Middleware(nil)(h.route()), "/llm/v1/chat/completions",
			`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
		}
		if got := firstTokenObservations() - before; got != 0 {
			t.Fatalf("a buffered response recorded %d first tokens, want none", got)
		}
	})
}
