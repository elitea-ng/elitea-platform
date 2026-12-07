package llmproxy

// provider_span.go — one span per provider call (ADR-0058 section 11, E8.4).
//
// NewTracedRouter wraps the LLMRouter the handler calls. Every provider call
// gets one span, "llm.provider_call", a child of the request span of the
// gRPC call that carried the request. The span carries the attributes of
// providerSpanAttributes and NOTHING else: no prompt, completion, tool
// payload, header, key or error message ever becomes a span name, an
// attribute or an event. The planted-marker test (trace_content_test.go)
// holds that rule.
//
// The span exists only when its parent records. With trace export off (no
// OTLP endpoint, or OTEL_SDK_DISABLED) the tracer provider is the no-op one,
// no parent records, and a call costs one context lookup: no span and no
// stream relay.
//
// A stream span ends when the provider closes the stream, not at the first
// chunk. The stream is relayed through one goroutine for that: it receives
// every chunk from the provider's channel and sends it on, unchanged and in
// order, on a channel of the same capacity, and closes that channel after
// the provider closed its own. The provider's close happens before the relay
// sees the channel closed, and that happens before the relay closes its own
// channel, so a reader that reads the context handle after its channel
// closed still reads it after the provider's close (the rule of the money
// path in CLAUDE.md is kept). Until the provider context is cancelled the
// relay drops no chunk. After the cancellation (every exit of the handler
// cancels it), it stops forwarding and drains the provider channel until the
// provider closes it: a reader that has gone cannot block the relay, and the
// span still ends. A chunk the provider sends after the cancellation was
// already unreliable (bifrost sends it in a select against the cancelled
// context).

import (
	"net/http"
	"slices"

	"github.com/maximhq/bifrost/core/schemas"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// ProviderSpanName is the name of the provider-call span.
const ProviderSpanName = "llm.provider_call"

// The provider-call span attributes. ProviderSpanAttributeKeys lists them
// all; nothing else is set on the span.
const (
	spanAttrProvider    = "elitea.provider"
	spanAttrModel       = "elitea.model"
	spanAttrOutcome     = "elitea.outcome"
	spanAttrStreaming   = "elitea.streaming"
	spanAttrStatusClass = "elitea.status_class"
	spanAttrRetryCount  = "elitea.retry_count"
)

// ProviderSpanAttributeKeys is the allowlist of the provider-call span: the
// only attribute keys the span ever carries.
var ProviderSpanAttributeKeys = []string{
	spanAttrProvider, spanAttrModel, spanAttrOutcome,
	spanAttrStreaming, spanAttrStatusClass, spanAttrRetryCount,
}

// tracerName is the instrumentation scope of the gateway's own spans.
const tracerName = "elitea-llm-gateway"

// tracedRouter is the LLMRouter that records one span per provider call.
type tracedRouter struct {
	inner  LLMRouter
	tracer trace.Tracer
}

// NewTracedRouter wraps inner so every provider call records a span. The
// composition root (cmd/elitea-llm-gateway) wraps the bifrost router with
// it; TestMainWiring holds that call.
func NewTracedRouter(inner LLMRouter) LLMRouter {
	return newTracedRouter(inner, otel.GetTracerProvider())
}

func newTracedRouter(inner LLMRouter, tp trace.TracerProvider) *tracedRouter {
	return &tracedRouter{inner: inner, tracer: tp.Tracer(tracerName)}
}

// providerCall is the bounded description of one call: the only facts that
// can reach the span.
type providerCall struct {
	provider  string
	model     string
	streaming bool
}

func callOf(provider schemas.ModelProvider, model string, streaming bool) providerCall {
	return providerCall{provider: providerAttr(string(provider)), model: metrics.ModelLabel(model), streaming: streaming}
}

// providerAttr is the provider attribute value: a provider compiled into
// the gateway, or "other" (a custom provider name is operator-authored).
func providerAttr(provider string) string {
	if slices.Contains(metrics.Providers, provider) {
		return provider
	}
	return metrics.Other
}

// start opens the span when the parent span records, else returns nil. It
// takes the concrete pointer so a nil context is seen as nil (as an
// interface it would not be).
func (r *tracedRouter) start(ctx *schemas.BifrostContext, call providerCall) trace.Span {
	if ctx == nil || !trace.SpanFromContext(ctx).IsRecording() {
		return nil
	}
	_, span := r.tracer.Start(ctx, ProviderSpanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String(spanAttrProvider, call.provider),
			attribute.String(spanAttrModel, call.model),
			attribute.Bool(spanAttrStreaming, call.streaming),
		))
	return span
}

// endProviderSpan sets the outcome attributes and ends span. status is the HTTP
// status of the provider answer: 200 for a success, the error's status (or
// 0 when it has none) for an error.
func endProviderSpan(ctx *schemas.BifrostContext, span trace.Span, bErr *schemas.BifrostError) {
	if span == nil {
		return
	}
	status := http.StatusOK
	if bErr != nil {
		status = 0
		if bErr.StatusCode != nil {
			status = *bErr.StatusCode
		}
	}
	retries := 0
	if ctx != nil {
		if n, ok := ctx.Value(schemas.BifrostContextKeyNumberOfRetries).(int); ok && n > 0 {
			retries = n
		}
	}
	span.SetAttributes(
		attribute.String(spanAttrOutcome, metrics.ProviderOutcome(status)),
		attribute.String(spanAttrStatusClass, metrics.StatusClass(status)),
		attribute.Int(spanAttrRetryCount, retries),
	)
	if bErr != nil {
		// The status class only: an error message can quote the request.
		span.SetStatus(otelcodes.Error, metrics.StatusClass(status))
	}
	span.End()
}

// unary runs one non-streaming provider call inside its span.
func traceUnary[Resp any](r *tracedRouter, ctx *schemas.BifrostContext, call providerCall, do func() (Resp, *schemas.BifrostError)) (Resp, *schemas.BifrostError) {
	span := r.start(ctx, call)
	resp, bErr := do()
	endProviderSpan(ctx, span, bErr)
	return resp, bErr
}

// traceStream runs one streaming provider call; the span ends when the
// provider closes the stream (see the file comment for the relay).
func (r *tracedRouter) traceStream(ctx *schemas.BifrostContext, call providerCall, do func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError)) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	span := r.start(ctx, call)
	in, bErr := do()
	if span == nil {
		return in, bErr
	}
	if bErr != nil || in == nil {
		endProviderSpan(ctx, span, bErr)
		return in, bErr
	}
	out := make(chan *schemas.BifrostStreamChunk, cap(in))
	done := ctx.Done()
	go func() {
		defer close(out)
		var last *schemas.BifrostError
		forwarding := true
		for chunk := range in {
			if chunk != nil && chunk.BifrostError != nil {
				last = chunk.BifrostError
			}
			if !forwarding {
				continue
			}
			// The provider context is the gateway's own (newStreamContext):
			// every exit of the handler cancels it, also when the handler
			// stopped reading out. Once it is cancelled, the relay stops
			// forwarding and drains in until the provider closes it, so the
			// relay never blocks on a reader that is gone, and the span ends.
			// A chunk sent after the cancellation was already unreliable
			// (stream_drain.go, accumulatedUsage), and out still closes only
			// after in closed, so the context handle is read after the
			// provider finished, as before.
			select {
			case out <- chunk:
			case <-done:
				forwarding = false
			}
		}
		endProviderSpan(ctx, span, last)
	}()
	return out, nil
}

func (r *tracedRouter) ChatCompletionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostChatResponse, *schemas.BifrostError) {
		return r.inner.ChatCompletionRequest(ctx, req)
	})
}

func (r *tracedRouter) ChatCompletionStreamRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, true)
	}
	return r.traceStream(ctx, call, func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
		return r.inner.ChatCompletionStreamRequest(ctx, req)
	})
}

func (r *tracedRouter) TextCompletionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostTextCompletionRequest) (*schemas.BifrostTextCompletionResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostTextCompletionResponse, *schemas.BifrostError) {
		return r.inner.TextCompletionRequest(ctx, req)
	})
}

func (r *tracedRouter) EmbeddingRequest(ctx *schemas.BifrostContext, req *schemas.BifrostEmbeddingRequest) (*schemas.BifrostEmbeddingResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostEmbeddingResponse, *schemas.BifrostError) {
		return r.inner.EmbeddingRequest(ctx, req)
	})
}

func (r *tracedRouter) ResponsesRequest(ctx *schemas.BifrostContext, req *schemas.BifrostResponsesRequest) (*schemas.BifrostResponsesResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostResponsesResponse, *schemas.BifrostError) {
		return r.inner.ResponsesRequest(ctx, req)
	})
}

func (r *tracedRouter) ResponsesStreamRequest(ctx *schemas.BifrostContext, req *schemas.BifrostResponsesRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, true)
	}
	return r.traceStream(ctx, call, func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
		return r.inner.ResponsesStreamRequest(ctx, req)
	})
}

func (r *tracedRouter) CountTokensRequest(ctx *schemas.BifrostContext, req *schemas.BifrostResponsesRequest) (*schemas.BifrostCountTokensResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostCountTokensResponse, *schemas.BifrostError) {
		return r.inner.CountTokensRequest(ctx, req)
	})
}

func (r *tracedRouter) ImageGenerationRequest(ctx *schemas.BifrostContext, req *schemas.BifrostImageGenerationRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
		return r.inner.ImageGenerationRequest(ctx, req)
	})
}

func (r *tracedRouter) ImageEditRequest(ctx *schemas.BifrostContext, req *schemas.BifrostImageEditRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
		return r.inner.ImageEditRequest(ctx, req)
	})
}

func (r *tracedRouter) ImageVariationRequest(ctx *schemas.BifrostContext, req *schemas.BifrostImageVariationRequest) (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostImageGenerationResponse, *schemas.BifrostError) {
		return r.inner.ImageVariationRequest(ctx, req)
	})
}

func (r *tracedRouter) SpeechRequest(ctx *schemas.BifrostContext, req *schemas.BifrostSpeechRequest) (*schemas.BifrostSpeechResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostSpeechResponse, *schemas.BifrostError) {
		return r.inner.SpeechRequest(ctx, req)
	})
}

func (r *tracedRouter) TranscriptionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostTranscriptionRequest) (*schemas.BifrostTranscriptionResponse, *schemas.BifrostError) {
	var call providerCall
	if req != nil {
		call = callOf(req.Provider, req.Model, false)
	}
	return traceUnary(r, ctx, call, func() (*schemas.BifrostTranscriptionResponse, *schemas.BifrostError) {
		return r.inner.TranscriptionRequest(ctx, req)
	})
}
