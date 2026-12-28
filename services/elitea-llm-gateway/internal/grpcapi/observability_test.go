package grpcapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
)

func installTestTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	return sr
}

func startTestServerWithLogger(t *testing.T, pki *testPKI, llm http.Handler, logger *slog.Logger) *Server {
	t.Helper()
	service, err := NewService(Config{LLM: llm, Status: http.NotFoundHandler(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	allow, err := ParseAllowlist("dns:elitea-main")
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(lis.Addr().String(), pki.serverTLS(t), allow, service)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	srv.addr = lis.Addr().String()
	return srv
}

func spanAttr(span sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString(), true
		}
	}
	return "", false
}

// TestSupportRefAndTraceContextExtractedFromGRPCMetadata verifies that a valid
// x-elitea-support-ref and W3C traceparent from gRPC metadata flow into the
// handler context, structured logs, OTel span, and gRPC trailers, while a
// spoofed X-Elitea-Support-Ref HTTP head header is dropped.
func TestSupportRefAndTraceContextExtractedFromGRPCMetadata(t *testing.T) {
	sr := installTestTracer(t)
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))

	var seenCtxRef, seenHeaderRef string
	llm := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCtxRef = faults.SupportRef(r.Context())
		seenHeaderRef = r.Header.Get("X-Elitea-Support-Ref")
		logger.InfoContext(r.Context(), "handled gateway request")
		w.WriteHeader(http.StatusOK)
	})

	pki := newTestPKI(t)
	srv := startTestServerWithLogger(t, pki, llm, logger)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	traceIDHex := "4bf92f3577b34da6a3ce929d0e0e4736"
	parentSpanHex := "00f067aa0ba902b7"
	traceparent := "00-" + traceIDHex + "-" + parentSpanHex + "-01"

	ctx := metadata.AppendToOutgoingContext(testContext(t),
		SupportRefMetadataKey, "sr-fedcba9876543210",
		"traceparent", traceparent,
	)
	var trailer metadata.MD
	_, err := client.ListModels(ctx, &gatewayv1.ListModelsRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodGet, "/llm/v1/models", "X-Elitea-Support-Ref", "sr-spoofed-head"),
	}}, grpc.Trailer(&trailer))
	if err != nil {
		t.Fatal(err)
	}

	if seenCtxRef != "sr-fedcba9876543210" || seenHeaderRef != "sr-fedcba9876543210" {
		t.Fatalf("support_ref = (ctx=%q, header=%q), want sr-fedcba9876543210", seenCtxRef, seenHeaderRef)
	}
	if vals := trailer.Get(TrailerSupportRefKey); len(vals) != 1 || vals[0] != "sr-fedcba9876543210" {
		t.Fatalf("trailer %s = %v, want [sr-fedcba9876543210]", TrailerSupportRefKey, vals)
	}

	var logEntry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &logEntry); err != nil {
		t.Fatalf("decode log line: %v (%s)", err, logBuf.String())
	}
	if logEntry["support_ref"] != "sr-fedcba9876543210" {
		t.Fatalf("log support_ref = %v, want sr-fedcba9876543210", logEntry["support_ref"])
	}

	spans := endedWithServerSpan(t, sr)
	if len(spans) == 0 {
		t.Fatal("expected at least one ended OTel span")
	}
	span := spans[len(spans)-1]
	if span.SpanContext().TraceID().String() != traceIDHex {
		t.Errorf("span TraceID = %s, want %s", span.SpanContext().TraceID(), traceIDHex)
	}
	wantParent, _ := trace.SpanIDFromHex(parentSpanHex)
	if span.Parent().SpanID() != wantParent {
		t.Errorf("span Parent SpanID = %s, want %s", span.Parent().SpanID(), wantParent)
	}
	if gotRef, ok := spanAttr(span, "elitea.support_ref"); !ok || gotRef != "sr-fedcba9876543210" {
		t.Errorf("span elitea.support_ref = (%q, %v), want sr-fedcba9876543210", gotRef, ok)
	}
}

func TestMalformedSupportRefIsRejectedAndReplaced(t *testing.T) {
	for _, bad := range []string{"bad\nref", "has space", "bad/slash", strings.Repeat("a", gatewaycodes.MaxSupportRefBytes+1)} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(SupportRefMetadataKey, bad))
		ref, fromMD := ExtractSupportRef(ctx)
		if fromMD {
			t.Fatalf("ExtractSupportRef(%q) accepted malformed metadata", bad)
		}
		if !strings.HasPrefix(ref, "sr-") || strings.Contains(ref, bad) {
			t.Fatalf("replacement ref = %q, expected fresh sr-*", ref)
		}
	}
}

// TestUnauthorizedCallerRejectedBeforeMetadataAndCarriesErrorInfo proves the
// mTLS allowlist runs before metadata extraction and attaches non-blank
// ErrorInfo fields on refusal.
func TestUnauthorizedCallerRejectedBeforeMetadataAndCarriesErrorInfo(t *testing.T) {
	sr := installTestTracer(t)
	pki := newTestPKI(t)
	srv := startTestServerWithLogger(t, pki, http.NotFoundHandler(), slog.New(slog.DiscardHandler))
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-worker"))

	ctx := metadata.AppendToOutgoingContext(testContext(t),
		SupportRefMetadataKey, "sr-forged-by-unauthorized",
	)
	_, err := client.ListModels(ctx, &gatewayv1.ListModelsRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodGet, "/llm/v1/models"),
	}})
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.PermissionDenied {
		t.Fatalf("status = %v, want PermissionDenied", err)
	}
	var info *errdetails.ErrorInfo
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			info = ei
			break
		}
	}
	if info == nil || info.GetReason() != gatewaycodes.ReasonClientNotAllowed ||
		info.GetMetadata()["provider"] == "" || info.GetMetadata()["error_code"] == "" {
		t.Fatalf("unexpected ErrorInfo: %+v", info)
	}
	for _, span := range endedWithServerSpan(t, sr) {
		if got, _ := spanAttr(span, "elitea.support_ref"); got == "sr-forged-by-unauthorized" {
			t.Fatal("unauthorized caller's support_ref reached an OTel span")
		}
	}
}

// TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo ensures panics never
// leak prompt/secret values to gRPC clients or structured logs.
func TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo(t *testing.T) {
	_ = installTestTracer(t)
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))

	pki := newTestPKI(t)
	srv := startTestServerWithLogger(t, pki, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("sk-secret-prompt-do-not-leak")
	}), logger)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	ctx := metadata.AppendToOutgoingContext(testContext(t), SupportRefMetadataKey, "sr-1122334455667788")
	_, err := client.CountTokens(ctx, &gatewayv1.CountTokensRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodPost, "/llm/v1/messages/count_tokens"),
	}})
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Internal {
		t.Fatalf("status = %v, want Internal", err)
	}
	if strings.Contains(st.Message(), "sk-secret-prompt-do-not-leak") {
		t.Fatalf("panic value leaked in gRPC status message: %q", st.Message())
	}
	if strings.Contains(logBuf.String(), "sk-secret-prompt-do-not-leak") {
		t.Fatalf("panic value leaked in structured log: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "internal.panic") || !strings.Contains(logBuf.String(), "sr-1122334455667788") {
		t.Fatalf("expected internal.panic and support_ref in log: %s", logBuf.String())
	}
}

type staticPolicySource struct{ snap *policy.Snapshot }

func (s staticPolicySource) Current() *policy.Snapshot { return s.snap }

// TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef drives
// the real chi router + llmproxy policy gate over GatewayService mTLS gRPC.
func TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef(t *testing.T) {
	sr := installTestTracer(t)
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))

	secret := []byte("0123456789abcdef0123456789abcdef")
	snap := policy.Compile([]policy.Row{{
		ID: "openai-only", Type: policy.TypeModelConfig, Section: "governance", Name: "openai-only", Enabled: true,
		Data: map[string]any{"scope": map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}, "providers": []any{"openai"}}},
	}}, time.Now())
	h := llmproxy.NewHandler(nil, logger, secret, llmproxy.WithGovernancePolicy(staticPolicySource{snap}, nil, nil))

	pki := newTestPKI(t)
	srv := startTestServerWithLogger(t, pki, api.NewRouter(h), logger)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	signed := http.Header{}
	llmproxy.SignIdentityHeaders(signed, secret, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000001", "", "")
	ctx := metadata.AppendToOutgoingContext(testContext(t),
		"x-elitea-project-id", "00000000-0000-0000-0000-000000000042",
		"x-elitea-user-id", "00000000-0000-0000-0000-000000000001",
		"x-elitea-identity-signature", signed.Get("X-Elitea-Identity-Signature"),
		SupportRefMetadataKey, "sr-aabbccddeeff0011",
	)
	var trailer metadata.MD
	stream, err := client.Messages(ctx, &gatewayv1.MessagesRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodPost, "/llm/v1/messages", "Content-Type", "application/json"),
		Body: []byte(`{"model":"anthropic/claude-3-5-sonnet","messages":[{"role":"user","content":"SECRET_PROMPT_NEVER_LOG"}]}`),
	}}, grpc.Trailer(&trailer))
	if err != nil {
		t.Fatal(err)
	}
	respHead, body := readStream(t, func() (*gatewayv1.ResponseFrame, error) {
		m, rerr := stream.Recv()
		return m.GetFrame(), rerr
	})
	if respHead.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", respHead.GetStatusCode(), body)
	}
	if strings.Contains(logBuf.String(), "SECRET_PROMPT_NEVER_LOG") {
		t.Fatalf("prompt content leaked into log: %s", logBuf.String())
	}

	if got := trailer.Get(TrailerProviderKey); len(got) != 1 || got[0] != "anthropic" {
		t.Errorf("trailer %s = %v, want [anthropic]", TrailerProviderKey, got)
	}
	if got := trailer.Get(TrailerErrorReasonKey); len(got) != 1 || got[0] != gatewaycodes.ReasonModelNotPermitted {
		t.Errorf("trailer %s = %v, want [%s]", TrailerErrorReasonKey, got, gatewaycodes.ReasonModelNotPermitted)
	}
	if got := trailer.Get(TrailerErrorCodeKey); len(got) != 1 || got[0] != gatewaycodes.CodeModelNotPermitted {
		t.Errorf("trailer %s = %v, want [%s]", TrailerErrorCodeKey, got, gatewaycodes.CodeModelNotPermitted)
	}
	if got := trailer.Get(TrailerSupportRefKey); len(got) != 1 || got[0] != "sr-aabbccddeeff0011" {
		t.Errorf("trailer %s = %v, want [sr-aabbccddeeff0011]", TrailerSupportRefKey, got)
	}

	var foundLog bool
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal log: %v (%s)", err, line)
		}
		if rec["error_code"] == gatewaycodes.CodeModelNotPermitted {
			foundLog = true
			if rec["provider"] != "anthropic" || rec["reason"] != gatewaycodes.ReasonModelNotPermitted || rec["support_ref"] != "sr-aabbccddeeff0011" {
				t.Fatalf("refusal log missing fields: %v", rec)
			}
		}
	}
	if !foundLog {
		t.Fatalf("expected refusal log line with error_code=%s, got:\n%s", gatewaycodes.CodeModelNotPermitted, logBuf.String())
	}

	spans := endedWithServerSpan(t, sr)
	if len(spans) == 0 {
		t.Fatal("expected ended OTel span")
	}
	span := spans[len(spans)-1]
	if p, _ := spanAttr(span, "elitea.provider"); p != "anthropic" {
		t.Errorf("span elitea.provider = %q, want anthropic", p)
	}
	if r, _ := spanAttr(span, "elitea.error_reason"); r != gatewaycodes.ReasonModelNotPermitted {
		t.Errorf("span elitea.error_reason = %q, want %s", r, gatewaycodes.ReasonModelNotPermitted)
	}
	if c, _ := spanAttr(span, "elitea.error_code"); c != gatewaycodes.CodeModelNotPermitted {
		t.Errorf("span elitea.error_code = %q, want %s", c, gatewaycodes.CodeModelNotPermitted)
	}
}

type mockMessagesStreamErrRouter struct {
	llmproxy.LLMRouter
	bErr *schemas.BifrostError
}

func (m *mockMessagesStreamErrRouter) ResponsesStreamRequest(_ *schemas.BifrostContext, _ *schemas.BifrostResponsesRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	return nil, m.bErr
}

// TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef
// proves /llm/v1/messages (stream: true) hitting streamAnthropic's pre-stream
// bErr branch preserves support_ref and gatewaycodes.RecordRefusal on spans and trailers.
func TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef(t *testing.T) {
	sr := installTestTracer(t)
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))

	secret := []byte("0123456789abcdef0123456789abcdef")
	router := &mockMessagesStreamErrRouter{
		bErr: &schemas.BifrostError{
			IsBifrostError: true,
			Error: &schemas.ErrorField{
				Message: "account: credential cfg-9: " + gatewaycodes.ReasonEgressNotAllowed,
			},
			ExtraFields: schemas.BifrostErrorExtraFields{
				RoutingInfo: schemas.RoutingInfo{Provider: schemas.Anthropic, Model: "claude-3-5-sonnet"},
			},
		},
	}
	h := llmproxy.NewHandler(router, logger, secret)

	pki := newTestPKI(t)
	srv := startTestServerWithLogger(t, pki, api.NewRouter(h), logger)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	signed := http.Header{}
	llmproxy.SignIdentityHeaders(signed, secret, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000001", "", "")
	ctx := metadata.AppendToOutgoingContext(testContext(t),
		"x-elitea-project-id", "00000000-0000-0000-0000-000000000042",
		"x-elitea-user-id", "00000000-0000-0000-0000-000000000001",
		"x-elitea-identity-signature", signed.Get("X-Elitea-Identity-Signature"),
		SupportRefMetadataKey, "sr-streamanth12345",
	)
	var trailer metadata.MD
	stream, err := client.Messages(ctx, &gatewayv1.MessagesRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodPost, "/llm/v1/messages", "Content-Type", "application/json"),
		Body: []byte(`{"model":"anthropic/claude-3-5-sonnet","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"STREAM_SECRET_PROMPT"}]}`),
	}}, grpc.Trailer(&trailer))
	if err != nil {
		t.Fatal(err)
	}
	respHead, body := readStream(t, func() (*gatewayv1.ResponseFrame, error) {
		m, rerr := stream.Recv()
		return m.GetFrame(), rerr
	})
	if respHead.GetStatusCode() != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", respHead.GetStatusCode(), body)
	}
	if strings.Contains(logBuf.String(), "STREAM_SECRET_PROMPT") || strings.Contains(string(body), "cfg-9") {
		t.Fatalf("prompt or credential id leaked: body=%s log=%s", body, logBuf.String())
	}

	if got := trailer.Get(TrailerProviderKey); len(got) != 1 || got[0] != "anthropic" {
		t.Errorf("trailer %s = %v, want [anthropic]", TrailerProviderKey, got)
	}
	if got := trailer.Get(TrailerErrorReasonKey); len(got) != 1 || got[0] != gatewaycodes.ReasonEgressNotAllowed {
		t.Errorf("trailer %s = %v, want [%s]", TrailerErrorReasonKey, got, gatewaycodes.ReasonEgressNotAllowed)
	}
	if got := trailer.Get(TrailerErrorCodeKey); len(got) != 1 || got[0] != gatewaycodes.CodeEgressNotAllowed {
		t.Errorf("trailer %s = %v, want [%s]", TrailerErrorCodeKey, got, gatewaycodes.CodeEgressNotAllowed)
	}
	if got := trailer.Get(TrailerSupportRefKey); len(got) != 1 || got[0] != "sr-streamanth12345" {
		t.Errorf("trailer %s = %v, want [sr-streamanth12345]", TrailerSupportRefKey, got)
	}

	spans := endedWithServerSpan(t, sr)
	if len(spans) == 0 {
		t.Fatal("expected ended OTel span")
	}
	span := spans[len(spans)-1]
	if p, _ := spanAttr(span, "elitea.provider"); p != "anthropic" {
		t.Errorf("span elitea.provider = %q, want anthropic", p)
	}
	if r, _ := spanAttr(span, "elitea.error_reason"); r != gatewaycodes.ReasonEgressNotAllowed {
		t.Errorf("span elitea.error_reason = %q, want %s", r, gatewaycodes.ReasonEgressNotAllowed)
	}
	if c, _ := spanAttr(span, "elitea.error_code"); c != gatewaycodes.CodeEgressNotAllowed {
		t.Errorf("span elitea.error_code = %q, want %s", c, gatewaycodes.CodeEgressNotAllowed)
	}
}

// endedWithServerSpan waits, up to 5 s, for a server span to end, then answers every
// ended span. The stats handler ends the call's server span after the
// response is written, so the client can return before the span is
// recorded; reading right after the call is a race.
func endedWithServerSpan(t *testing.T, recorder *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		spans := recorder.Ended()
		for _, span := range spans {
			if span.SpanKind() == trace.SpanKindServer {
				return spans
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no server span ended within 5 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
