package llmproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/cost"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/hopmarker"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

type captureErrorCodeWriter struct {
	*httptest.ResponseRecorder
	errorCode string
}

func (w *captureErrorCodeWriter) SetErrorCode(code string) {
	if w.errorCode == "" {
		w.errorCode = code
	}
}

var _ requestlog.ErrorCodeSetter = (*captureErrorCodeWriter)(nil)

func decodeLastLogLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) == 0 || lines[len(lines)-1] == "" {
		t.Fatalf("expected at least one log line, got empty buffer")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &out); err != nil {
		t.Fatalf("unmarshal log line: %v (%s)", err, lines[len(lines)-1])
	}
	return out
}

func TestEgressRefusalPopulatesProviderReasonErrorCodeAndRedactsSecrets(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))
	h := &Handler{logger: logger}

	ctx := faults.WithSupportRef(context.Background(), "sr-egress1234567890")
	ctx = gatewaycodes.WithRefusalRecorder(ctx)

	// Simulate bifrost/core wrapping account.ErrEgressNotAllowed without RoutingInfo.Provider.
	bErr := &schemas.BifrostError{
		IsBifrostError: true,
		StatusCode:     intPtr(http.StatusInternalServerError),
		Error: &schemas.ErrorField{
			Message: "failed to select key: account: credential cred-internal-42: " + account.EgressNotAllowedReason + " https://secret-internal.corp/v1?api_key=sk-SECRETKEY123",
		},
		ExtraFields: schemas.BifrostErrorExtraFields{
			RoutingInfo: schemas.RoutingInfo{RequestedProvider: schemas.VLLM},
		},
	}

	rec := &captureErrorCodeWriter{ResponseRecorder: httptest.NewRecorder()}
	h.writeOpenAIErrorContext(ctx, rec, bErr)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if rec.errorCode != gatewaycodes.CodeEgressNotAllowed {
		t.Fatalf("requestlog errorCode = %q, want %q", rec.errorCode, gatewaycodes.CodeEgressNotAllowed)
	}
	bodyStr := rec.Body.String()
	if strings.Contains(bodyStr, "cred-internal-42") || strings.Contains(bodyStr, "secret-internal.corp") || strings.Contains(bodyStr, "sk-SECRETKEY123") {
		t.Fatalf("client error body leaked internal credential/host/secret: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, gatewaycodes.CodeEgressNotAllowed) {
		t.Fatalf("client error body missing %q: %s", gatewaycodes.CodeEgressNotAllowed, bodyStr)
	}

	line := decodeLastLogLine(t, &logBuf)
	if line["provider"] != "vllm" {
		t.Errorf("log provider = %v, want vllm", line["provider"])
	}
	if line["reason"] != gatewaycodes.ReasonEgressNotAllowed {
		t.Errorf("log reason = %v, want %s", line["reason"], gatewaycodes.ReasonEgressNotAllowed)
	}
	if line["error_code"] != gatewaycodes.CodeEgressNotAllowed {
		t.Errorf("log error_code = %v, want %s", line["error_code"], gatewaycodes.CodeEgressNotAllowed)
	}
	if line["support_ref"] != "sr-egress1234567890" {
		t.Errorf("log support_ref = %v, want sr-egress1234567890", line["support_ref"])
	}
	if strings.Contains(logBuf.String(), "sk-SECRETKEY123") || strings.Contains(logBuf.String(), "secret-internal.corp") {
		t.Fatalf("log leaked secret/host: %s", logBuf.String())
	}

	recorded, ok := gatewaycodes.RecordedRefusal(ctx)
	if !ok || recorded.Provider != "vllm" || recorded.Reason != gatewaycodes.ReasonEgressNotAllowed || recorded.ErrorCode != gatewaycodes.CodeEgressNotAllowed {
		t.Fatalf("recorded refusal = %+v (ok=%v)", recorded, ok)
	}
}

func TestPolicyAndGuardrailRefusalsNeverLeaveProviderReasonOrErrorCodeBlank(t *testing.T) {
	t.Run("model allowlist with unresolved provider defaults non-blank", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		snap := snapshotOf(t, govRow(policy.TypeModelConfig, "openai-only", map[string]any{
			"scope": map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}, "providers": []any{"openai"}},
		}))
		h := newTestHandler(&trackingRouter{}, logger, nil,
			WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
			WithGovernancePolicy(fixedPolicy{snap}, nil, nil))

		req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
			strings.NewReader(`{"model":"bare-model","messages":[{"role":"user","content":"TOP_SECRET_PROMPT"}]}`))
		req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
		req = req.WithContext(faults.WithSupportRef(req.Context(), "sr-modelallow1234"))
		rec := httptest.NewRecorder()
		h.Chat(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != gatewaycodes.ProviderGateway || line["reason"] != gatewaycodes.ReasonModelNotPermitted ||
			line["error_code"] != gatewaycodes.CodeModelNotPermitted || line["support_ref"] != "sr-modelallow1234" {
			t.Fatalf("unexpected log fields: %v", line)
		}
		if strings.Contains(logBuf.String(), "TOP_SECRET_PROMPT") {
			t.Fatalf("prompt leaked in log: %s", logBuf.String())
		}
	})

	t.Run("MCP allowlist refusal populates provider reason error_code", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		snap := snapshotOf(t, govRow(policy.TypeMCPAllowlist, "approved", map[string]any{
			"scope": map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}},
			"mcp":   map[string]any{"allowlist": []any{"github"}},
		}))
		h := newTestHandler(&trackingRouter{}, logger, nil,
			WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
			WithGovernancePolicy(fixedPolicy{snap}, nil, nil))

		req := mcpChatReq(t, "00000000-0000-0000-0000-000000000042", "evil-mcp")
		req = req.WithContext(faults.WithSupportRef(req.Context(), "sr-mcpallow123456"))
		rec := httptest.NewRecorder()
		h.Chat(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != gatewaycodes.ReasonMCPServerNotPermitted ||
			line["error_code"] != gatewaycodes.CodeMCPServerNotPermitted || line["support_ref"] != "sr-mcpallow123456" {
			t.Fatalf("unexpected log fields: %v", line)
		}
	})

	t.Run("authored rate limit refusal populates provider reason error_code", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		snap := snapshotOf(t, govRow(policy.TypeRateLimit, "tight", map[string]any{
			"scope":      map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}},
			"rate_limit": map[string]any{"requests_per_min": 1.0},
		}))
		limiter := policy.NewLimiter(policy.LimiterConfig{
			Counter: newStubCounter(),
			Subject: func(kind, key string, window int64) string { return kind + key },
		})
		h := newTestHandler(&trackingRouter{chatResp: &schemas.BifrostChatResponse{ID: "ok"}}, logger, nil,
			WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
			WithGovernancePolicy(fixedPolicy{snap}, limiter, nil))

		makeReq := func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
				strings.NewReader(`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"SECRET_RATE_PROMPT"}]}`))
			r.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
			return r.WithContext(faults.WithSupportRef(r.Context(), "sr-ratelimit12345"))
		}
		// Consume the 1-request allowance, then verify the refused 2nd request.
		first := httptest.NewRecorder()
		h.Chat(first, makeReq())
		if first.Code != http.StatusOK {
			t.Fatalf("first status = %d, want 200; body=%s", first.Code, first.Body.String())
		}
		logBuf.Reset()

		rec := httptest.NewRecorder()
		h.Chat(rec, makeReq())

		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429; body=%s", rec.Code, rec.Body.String())
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != gatewaycodes.ReasonPolicyRateLimitExceeded ||
			line["error_code"] != gatewaycodes.CodeRateLimitExceeded || line["support_ref"] != "sr-ratelimit12345" {
			t.Fatalf("unexpected log fields: %v", line)
		}
		if strings.Contains(logBuf.String(), "SECRET_RATE_PROMPT") {
			t.Fatalf("prompt leaked in log: %s", logBuf.String())
		}
	})

	t.Run("guardrail block populates provider reason error_code and redacts secret", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		snap := snapshotOf(t, secretsRow("input", "block"))
		h := newTestHandler(&trackingRouter{}, logger, nil,
			WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
			WithGovernancePolicy(fixedPolicy{snap}, nil, nil))

		req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
			strings.NewReader(`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"my token is `+guardTestSecret+`"}]}`))
		req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
		req = req.WithContext(faults.WithSupportRef(req.Context(), "sr-guardrail12345"))
		rec := httptest.NewRecorder()
		h.Chat(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
		if strings.Contains(logBuf.String(), guardTestSecret) {
			t.Fatalf("matched secret leaked into log: %s", logBuf.String())
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != gatewaycodes.ReasonGuardrailBlocked ||
			line["error_code"] != gatewaycodes.CodeGuardrailBlocked || line["support_ref"] != "sr-guardrail12345" {
			t.Fatalf("unexpected log fields: %v", line)
		}
	})

	t.Run("check_connection egress refusal populates provider reason error_code", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		h := newTestHandler(&trackingRouter{}, logger, nil, WithEgressPolicy(fakeEgressPolicy{allow: false}))

		ctx := faults.WithSupportRef(context.Background(), "sr-probeegress123")
		if _, ok := h.egressAllowsAll(ctx, "open_ai", []string{"https://evil.internal/v1"}); ok {
			t.Fatal("expected egress refusal")
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != gatewaycodes.ReasonEgressNotAllowed ||
			line["error_code"] != gatewaycodes.CodeEgressNotAllowed || line["support_ref"] != "sr-probeegress123" {
			t.Fatalf("unexpected log fields: %v", line)
		}
	})

	t.Run("hop guard circular routing refusal populates provider reason error_code", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		marker := hopmarker.New([]byte("0123456789abcdef0123456789abcdef"))
		h := newTestHandler(&trackingRouter{}, logger, nil, WithHopMarker(marker))

		req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		req.Header.Set(hopmarker.Header, marker.Value())
		req = req.WithContext(faults.WithSupportRef(req.Context(), "sr-hopguard123456"))
		rec := httptest.NewRecorder()
		h.HopGuard(http.NotFoundHandler()).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != gatewaycodes.ProviderGateway || line["reason"] != gatewaycodes.ReasonCircularRouting ||
			line["error_code"] != gatewaycodes.CodeCircularRouting || line["support_ref"] != "sr-hopguard123456" {
			t.Fatalf("unexpected log fields: %v", line)
		}
	})

	t.Run("audio budget and unpriced refusals record provider reason error_code", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))

		gate := &fakeBudgetChecker{
			checkVerdict: failmode.Decision{Verdict: failmode.Block402, State: failmode.StateNATSHealthy},
			updated:      make(chan struct{}),
		}
		hBudget := newTestHandler(&trackingRouter{}, logger, nil,
			WithBudgetGate(gate, &fakeCostEstimator{totalNano: 100}))
		reqBudget := audioBudgetRequest(t, "/llm/v1/audio/speech")
		ctxBudget := gatewaycodes.WithRefusalRecorder(faults.WithSupportRef(reqBudget.Context(), "sr-audiobudget12"))
		recBudget := httptest.NewRecorder()
		hBudget.route().ServeHTTP(recBudget, reqBudget.WithContext(ctxBudget))
		if recBudget.Code != http.StatusPaymentRequired {
			t.Fatalf("status = %d, want 402; body=%s", recBudget.Code, recBudget.Body.String())
		}
		gotBudget, ok := gatewaycodes.RecordedRefusal(ctxBudget)
		if !ok || gotBudget.Provider != "openai" || gotBudget.Reason != gatewaycodes.ReasonBudgetExceeded ||
			gotBudget.ErrorCode != budgetCodeProject {
			t.Fatalf("recorded audio budget refusal = %+v, ok=%v", gotBudget, ok)
		}

		// audio_unpriced (501)
		hUnpriced := newTestHandler(&trackingRouter{}, logger, nil,
			WithBudgetGate(&fakeBudgetChecker{
				checkVerdict: failmode.Decision{Verdict: failmode.Allow, Budgeted: true, State: failmode.StateNATSHealthy},
				updated:      make(chan struct{}),
			}, &audioUnpricedEstimator{fakeCostEstimator{source: cost.SourceDefault}}))
		reqUnpriced := audioBudgetRequest(t, "/llm/v1/audio/speech")
		ctxUnpriced := gatewaycodes.WithRefusalRecorder(faults.WithSupportRef(reqUnpriced.Context(), "sr-audiounpriced"))
		recUnpriced := httptest.NewRecorder()
		hUnpriced.route().ServeHTTP(recUnpriced, reqUnpriced.WithContext(ctxUnpriced))
		if recUnpriced.Code != http.StatusNotImplemented {
			t.Fatalf("status = %d, want 501; body=%s", recUnpriced.Code, recUnpriced.Body.String())
		}
		gotUnpriced, ok := gatewaycodes.RecordedRefusal(ctxUnpriced)
		if !ok || gotUnpriced.Provider != "openai" || gotUnpriced.Reason != "AUDIO_UNPRICED" ||
			gotUnpriced.ErrorCode != "audio_unpriced" {
			t.Fatalf("recorded audio_unpriced refusal = %+v, ok=%v", gotUnpriced, ok)
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != "AUDIO_UNPRICED" ||
			line["error_code"] != "audio_unpriced" || line["support_ref"] != "sr-audiounpriced" {
			t.Fatalf("unexpected audio_unpriced log fields: %v", line)
		}
	})

	t.Run("image budget refusal records provider reason error_code", func(t *testing.T) {
		gate := &fakeBudgetChecker{
			checkVerdict: failmode.Decision{Verdict: failmode.Block402, State: failmode.StateNATSHealthy},
			updated:      make(chan struct{}),
		}
		h := newTestHandler(&trackingRouter{}, nil, nil,
			WithBudgetGate(gate, &fakeCostEstimator{totalNano: 100}))
		req := httptest.NewRequest(http.MethodPost, "/llm/v1/images/generations",
			strings.NewReader(`{"model":"openai/dall-e-3","prompt":"cat"}`))
		req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
		ctx := gatewaycodes.WithRefusalRecorder(req.Context())
		rec := httptest.NewRecorder()
		h.route().ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("status = %d, want 402; body=%s", rec.Code, rec.Body.String())
		}
		got, ok := gatewaycodes.RecordedRefusal(ctx)
		if !ok || got.Provider != "openai" || got.Reason != gatewaycodes.ReasonBudgetExceeded ||
			got.ErrorCode != budgetCodeProject {
			t.Fatalf("recorded image refusal = %+v, ok=%v", got, ok)
		}
	})

	t.Run("loop breaker refusal logs ReasonLoopBreaker/CodeLoopBreaker while keeping HTTP rate_limit_exceeded", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(logx.Wrap(slog.NewJSONHandler(&logBuf, nil), nil))
		router := &trackingRouter{}
		router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
		clk := &testClock{t: time.Unix(1_700_000_000, 0)}
		h := newTestHandler(router, logger, nil,
			WithLoopBreakerClock(testLoopParams(), clk.now))

		makeReq := func(ctx context.Context) *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions",
				strings.NewReader(`{"model":"openai/gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
			r.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
			return r.WithContext(ctx)
		}
		for i := 0; i < testLoopThreshold-1; i++ {
			first := httptest.NewRecorder()
			h.Chat(first, makeReq(context.Background()))
			if first.Code != http.StatusOK {
				t.Fatalf("request %d status = %d, want 200; body=%s", i+1, first.Code, first.Body.String())
			}
		}
		logBuf.Reset()

		ctx := gatewaycodes.WithRefusalRecorder(faults.WithSupportRef(context.Background(), "sr-loopbreak1234"))
		second := httptest.NewRecorder()
		h.Chat(second, makeReq(ctx))
		if second.Code != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want 429; body=%s", second.Code, second.Body.String())
		}
		var body openAIError
		if err := json.Unmarshal(second.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body.Error.Code != "rate_limit_exceeded" {
			t.Errorf("HTTP body error.code = %q, want rate_limit_exceeded", body.Error.Code)
		}
		line := decodeLastLogLine(t, &logBuf)
		if line["provider"] != "openai" || line["reason"] != gatewaycodes.ReasonLoopBreaker ||
			line["error_code"] != gatewaycodes.CodeLoopBreaker || line["support_ref"] != "sr-loopbreak1234" {
			t.Fatalf("unexpected loop breaker log fields: %v", line)
		}
		got, ok := gatewaycodes.RecordedRefusal(ctx)
		if !ok || got.Provider != "openai" || got.Reason != gatewaycodes.ReasonLoopBreaker ||
			got.ErrorCode != gatewaycodes.CodeLoopBreaker {
			t.Fatalf("recorded loop breaker refusal = %+v, ok=%v", got, ok)
		}
	})
}
