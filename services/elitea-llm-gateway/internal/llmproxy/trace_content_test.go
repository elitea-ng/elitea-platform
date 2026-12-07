package llmproxy

// ADR-0058 E8.4 (#2437) and decision 7: the planted-marker test of the
// provider-call span. A marker placed in the prompt, the tool payload and a
// credential must be absent from every span the gateway records.

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const (
	markerPrompt     = "PLANTED-PROMPT-7f3a"
	markerTool       = "PLANTED-TOOL-9c1d"
	markerCredential = "PLANTED-CRED-2b8e"
	markerCompletion = "PLANTED-COMPLETION-5e60"
)

var plantedMarkers = []string{markerPrompt, markerTool, markerCredential, markerCompletion}

// plantedChatRequest carries a marker in the prompt and in the tool payload.
func plantedChatRequest() *schemas.BifrostChatRequest {
	prompt := "summarise " + markerPrompt
	toolDescription := "tool " + markerTool
	return &schemas.BifrostChatRequest{
		Provider: schemas.OpenAI,
		Model:    "gpt-4o",
		Input: []schemas.ChatMessage{{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: &prompt},
		}},
		Params: &schemas.ChatParameters{Tools: []schemas.ChatTool{{
			Type:     "function",
			Function: &schemas.ChatToolFunction{Name: markerTool, Description: &toolDescription},
		}}},
	}
}

// plantedError is a provider error whose message quotes the credential and
// the prompt, as upstream errors routinely do.
func plantedError() *schemas.BifrostError {
	status := http.StatusUnauthorized
	return &schemas.BifrostError{
		StatusCode: &status,
		Error:      &schemas.ErrorField{Message: "invalid key " + markerCredential + " for " + markerPrompt},
	}
}

// requestContext is a bifrost context under a recording request span; the
// credential marker is on it, where bifrost reads key selections from.
func requestContext(t *testing.T, tp trace.TracerProvider) (*schemas.BifrostContext, trace.Span) {
	t.Helper()
	parent, span := tp.Tracer("test").Start(context.Background(), "request")
	ctx, cancel := schemas.NewBifrostContextWithCancel(parent)
	t.Cleanup(cancel)
	ctx.SetValue(schemas.BifrostContextKeyAPIKeyName, markerCredential)
	ctx.SetValue(schemas.BifrostContextKeyNumberOfRetries, 2)
	return ctx, span
}

// assertNoMarker fails when any marker is in any part of a span.
func assertNoMarker(t *testing.T, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, span := range spans {
		parts := []string{span.Name(), span.Status().Description}
		for _, kv := range span.Attributes() {
			parts = append(parts, string(kv.Key), kv.Value.String())
		}
		for _, ev := range span.Events() {
			parts = append(parts, ev.Name)
			for _, kv := range ev.Attributes {
				parts = append(parts, string(kv.Key), kv.Value.String())
			}
		}
		for _, part := range parts {
			for _, marker := range plantedMarkers {
				if strings.Contains(part, marker) {
					t.Errorf("span %q carries the planted marker %s in %q", span.Name(), marker, part)
				}
			}
		}
	}
}

// providerSpans are the ended provider-call spans.
func providerSpans(sr *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, span := range sr.Ended() {
		if span.Name() == ProviderSpanName {
			out = append(out, span)
		}
	}
	return out
}

// assertAllowlisted fails on an attribute key outside the allowlist.
func assertAllowlisted(t *testing.T, span sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, kv := range span.Attributes() {
		if !slices.Contains(ProviderSpanAttributeKeys, string(kv.Key)) {
			t.Errorf("provider span attribute %q is not on the allowlist %v", kv.Key, ProviderSpanAttributeKeys)
		}
	}
}

func attrOf(span sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.String()
		}
	}
	return ""
}

func TestProviderSpanCarriesNoContent(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	completion := markerCompletion
	inner := &fakeRouter{
		chatResp: &schemas.BifrostChatResponse{Choices: []schemas.BifrostResponseChoice{{
			ChatNonStreamResponseChoice: &schemas.ChatNonStreamResponseChoice{
				Message: &schemas.ChatMessage{Content: &schemas.ChatMessageContent{ContentStr: &completion}},
			},
		}}},
	}
	router := newTracedRouter(inner, tp)

	ctx, parent := requestContext(t, tp)
	if _, bErr := router.ChatCompletionRequest(ctx, plantedChatRequest()); bErr != nil {
		t.Fatalf("unexpected error: %v", bErr)
	}
	inner.chatResp, inner.chatErr = nil, plantedError()
	if _, bErr := router.ChatCompletionRequest(ctx, plantedChatRequest()); bErr == nil {
		t.Fatal("want the planted provider error")
	}
	parent.End()

	spans := providerSpans(sr)
	if len(spans) != 2 {
		t.Fatalf("provider spans = %d, want 2", len(spans))
	}
	for _, span := range spans {
		if span.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Errorf("provider span parent = %s, want the request span %s", span.Parent().SpanID(), parent.SpanContext().SpanID())
		}
		assertAllowlisted(t, span)
		if attrOf(span, spanAttrProvider) != "openai" || attrOf(span, spanAttrStreaming) != "false" || attrOf(span, spanAttrRetryCount) != "2" {
			t.Errorf("provider span attributes = %v", span.Attributes())
		}
	}
	if attrOf(spans[0], spanAttrOutcome) != "success" || attrOf(spans[0], spanAttrStatusClass) != "2xx" {
		t.Errorf("success span attributes = %v", spans[0].Attributes())
	}
	if attrOf(spans[1], spanAttrOutcome) != "client_error" || attrOf(spans[1], spanAttrStatusClass) != "4xx" {
		t.Errorf("error span attributes = %v", spans[1].Attributes())
	}
	assertNoMarker(t, sr.Ended())
}

// TestStreamProviderSpanEndsWhenTheStreamEnds: the span of a stream ends
// when the provider closes the stream, not at the first chunk; every chunk
// is relayed in order; no chunk content reaches the span.
func TestStreamProviderSpanEndsWhenTheStreamEnds(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	in := make(chan *schemas.BifrostStreamChunk, 1)
	router := newTracedRouter(&fakeRouter{streamChan: in}, tp)
	ctx, parent := requestContext(t, tp)

	out, bErr := router.ChatCompletionStreamRequest(ctx, plantedChatRequest())
	if bErr != nil {
		t.Fatalf("unexpected error: %v", bErr)
	}
	if cap(out) != cap(in) {
		t.Fatalf("relay capacity = %d, want %d", cap(out), cap(in))
	}

	first := &schemas.BifrostStreamChunk{}
	in <- first
	if got := <-out; got != first {
		t.Fatal("the first chunk was not relayed unchanged")
	}
	if n := len(providerSpans(sr)); n != 0 {
		t.Fatalf("provider span ended at the first chunk (%d ended)", n)
	}

	last := &schemas.BifrostStreamChunk{BifrostError: plantedError()}
	in <- last
	close(in)
	if got := <-out; got != last {
		t.Fatal("the last chunk was not relayed unchanged")
	}
	if _, open := <-out; open {
		t.Fatal("the relay did not close after the provider closed")
	}
	parent.End()

	spans := providerSpans(sr)
	if len(spans) != 1 {
		t.Fatalf("provider spans = %d, want 1 after the stream ended", len(spans))
	}
	assertAllowlisted(t, spans[0])
	if attrOf(spans[0], spanAttrStreaming) != "true" || attrOf(spans[0], spanAttrStatusClass) != "4xx" {
		t.Errorf("stream span attributes = %v", spans[0].Attributes())
	}
	assertNoMarker(t, sr.Ended())
}

// TestProviderSpanCostsNothingWithoutARecordingParent: with the no-op
// tracer provider (no endpoint) there is no span and no relay: the
// provider's own channel goes to the handler.
func TestProviderSpanCostsNothingWithoutARecordingParent(t *testing.T) {
	in := make(chan *schemas.BifrostStreamChunk)
	router := newTracedRouter(&fakeRouter{streamChan: in}, tracenoop.NewTracerProvider())
	ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
	defer cancel()

	out, _ := router.ChatCompletionStreamRequest(ctx, plantedChatRequest())
	if out != in {
		t.Fatal("a relay was started with no recording parent span")
	}
}

// TestStreamRelayEndsWhenTheReaderLeavesAndTheProviderIsCancelled: the
// handler stops reading the relay and cancels the provider context (a
// disconnect, an early settle). The relay must not block on its send: it
// drains the provider channel, closes the relay and ends the span.
func TestStreamRelayEndsWhenTheReaderLeavesAndTheProviderIsCancelled(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	in := make(chan *schemas.BifrostStreamChunk) // unbuffered: the relay's out is too
	router := newTracedRouter(&fakeRouter{streamChan: in}, tp)
	parentCtx, parent := tp.Tracer("test").Start(context.Background(), "request")
	ctx, cancel := schemas.NewBifrostContextWithCancel(parentCtx)
	t.Cleanup(cancel)

	out, bErr := router.ChatCompletionStreamRequest(ctx, plantedChatRequest())
	if bErr != nil {
		t.Fatalf("unexpected error: %v", bErr)
	}
	// The provider sends one chunk that nobody reads, then the gateway
	// cancels the provider context; the provider sends one more and closes.
	in <- &schemas.BifrostStreamChunk{}
	cancel()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		in <- &schemas.BifrostStreamChunk{}
		close(in)
	}()
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay stopped reading the provider channel after the cancellation")
	}
	deadline := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-out:
		case <-deadline:
			t.Fatal("the relay never closed")
		}
	}
	parent.End()
	if n := len(providerSpans(sr)); n != 1 {
		t.Fatalf("provider spans = %d, want 1 after the cancelled stream", n)
	}
}
