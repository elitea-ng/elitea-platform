package llmproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

func TestGatewayClient_PropagatesSupportRefAndOTelMetadata(t *testing.T) {
	var (
		gotMD      metadata.MD
		gotHeaders http.Header
	)
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMD, _ = metadata.FromIncomingContext(r.Context())
		gotHeaders = r.Header.Clone()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	p := proxyTo(t, backend, "sekret")

	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
		Remote:     false,
	})

	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	req.Header.Set(httperr.SupportRefHeader, "sr-forged-00000000")
	ctx := trace.ContextWithSpanContext(req.Context(), sc)
	ctx = faults.WithSupportRef(ctx, "sr-aabbccddeeff0011")
	ctx = middleware.ContextWithProject(ctx, middleware.ProjectContext{ProjectID: pid(7)})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if got := gotMD.Get(MetadataSupportRef); len(got) != 1 || got[0] != "sr-aabbccddeeff0011" {
		t.Fatalf("gRPC metadata %s = %v, want [sr-aabbccddeeff0011]", MetadataSupportRef, got)
	}
	if forged := gotHeaders.Get(httperr.SupportRefHeader); forged != "" {
		t.Fatalf("client-forged %s header reached gateway HTTP head: %q", httperr.SupportRefHeader, forged)
	}
	tp := gotMD.Get("traceparent")
	if len(tp) != 1 || !strings.HasPrefix(tp[0], "00-"+traceID.String()+"-") || !strings.HasSuffix(tp[0], "-01") {
		t.Fatalf("gRPC metadata traceparent = %v, want W3C traceparent for trace %s", tp, traceID)
	}
}

func TestGatewayClient_GovernanceStatusAndUnsafeSupportRefSanitization(t *testing.T) {
	var gotMD metadata.MD
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMD, _ = metadata.FromIncomingContext(r.Context())
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	client := gatewayTo(t, backend, "sekret")

	// Valid support_ref propagates on GovernanceStatus too.
	ctx := faults.WithSupportRef(t.Context(), "sr-9988776655443322")
	if _, err := client.GovernanceStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if got := gotMD.Get(MetadataSupportRef); len(got) != 1 || got[0] != "sr-9988776655443322" {
		t.Fatalf("GovernanceStatus metadata %s = %v, want [sr-9988776655443322]", MetadataSupportRef, got)
	}

	// Control characters in support_ref are rejected before attaching metadata.
	gotMD = nil
	badCtx := faults.WithSupportRef(context.Background(), "sr-bad\r\nx-injected: 1")
	if _, err := client.GovernanceStatus(badCtx); err != nil {
		t.Fatal(err)
	}
	if got := gotMD.Get(MetadataSupportRef); len(got) != 0 {
		t.Fatalf("malformed support_ref propagated: %v", got)
	}
}

func TestProxy_FaultLogsCarrySupportRefAndNoSecrets(t *testing.T) {
	backend := llmproxytest.Start(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	client := gatewayTo(t, backend, "sekret")
	backend.Close()

	var logs bytes.Buffer
	p, err := New(Config{
		Gateway: client,
		Logger:  logx.New(&logs, logx.Options{}),
	})
	if err != nil {
		t.Fatal(err)
	}

	const secretPrompt = "TOP_SECRET_PROMPT_DO_NOT_LOG"
	const secretToken = "sk-secret-bearer-token-999"
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"`+secretPrompt+`"}]}`))
	req.Header.Set("Authorization", "Bearer "+secretToken)
	ctx := faults.WithSupportRef(req.Context(), "sr-1122334455667788")
	ctx = middleware.ContextWithProject(ctx, middleware.ProjectContext{ProjectID: pid(7)})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}

	logOutput := logs.String()
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logOutput)), &line); err != nil {
		t.Fatalf("unmarshal log line %q: %v", logOutput, err)
	}
	if line["code"] != faults.LlmproxyGatewayUnavailable.String() {
		t.Fatalf("code = %v, want %s", line["code"], faults.LlmproxyGatewayUnavailable)
	}
	if line["support_ref"] != "sr-1122334455667788" {
		t.Fatalf("support_ref = %v, want sr-1122334455667788", line["support_ref"])
	}
	if line["path"] != "/llm/v1/chat/completions" {
		t.Fatalf("path = %v, want /llm/v1/chat/completions", line["path"])
	}
	for _, forbidden := range []string{secretPrompt, secretToken} {
		if strings.Contains(logOutput, forbidden) {
			t.Fatalf("log leaked %q: %s", forbidden, logOutput)
		}
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("HTTP response leaked %q: %s", forbidden, rec.Body.String())
		}
	}
}

type tracingExecutionVerifierStub struct {
	allow bool
}

func (s tracingExecutionVerifierStub) VerifyExecution(_ context.Context, projectID, _, _, _, executionID string) (bool, error) {
	return s.allow && projectID == pid(7).String() && executionID == "exec-worker-9988", nil
}

func TestProxy_BindsVerifiedExecutionIDAsSupportRef(t *testing.T) {
	var gotMD metadata.MD
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMD, _ = metadata.FromIncomingContext(r.Context())
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	client := gatewayTo(t, backend, "sekret")
	p, err := New(Config{
		Gateway:           client,
		ExecutionVerifier: tracingExecutionVerifierStub{allow: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	req.Header.Set(HeaderExecutionID, "exec-worker-9988")
	// Even when middleware already stamped a random sr-*, verified execution_id binds support_ref.
	ctx := faults.WithSupportRef(req.Context(), "sr-random-middleware")
	ctx = middleware.ContextWithProject(ctx, middleware.ProjectContext{ProjectID: pid(7)})
	ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000011"})

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := gotMD.Get(MetadataSupportRef); len(got) != 1 || got[0] != "exec-worker-9988" {
		t.Fatalf("gRPC metadata %s = %v, want [exec-worker-9988]", MetadataSupportRef, got)
	}

	// Unverified execution_id must NOT overwrite support_ref.
	gotMD = nil
	pDenied, err := New(Config{
		Gateway:           client,
		ExecutionVerifier: tracingExecutionVerifierStub{allow: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	pDenied.ServeHTTP(rec2, req.WithContext(ctx))
	if rec2.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	if got := gotMD.Get(MetadataSupportRef); len(got) != 1 || got[0] != "sr-random-middleware" {
		t.Fatalf("unverified execution_id overwrote support_ref: %v", got)
	}
}
