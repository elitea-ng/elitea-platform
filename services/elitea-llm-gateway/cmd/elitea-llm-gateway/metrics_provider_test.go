package main

// ADR-0058 E8.22 (#2694): the provider, model, token, time-to-first-token
// and guardrail latency families are served on /metrics by the gateway
// composition (the real router with the request log middleware, the real
// handler and the real metrics route, over HTTP), and move for an admitted
// streamed request, a failed request and a model outside the catalogue.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	gatewaymetrics "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

// providerTestRouter streams three content chunks for a streamed chat and
// fails every unary chat with a provider 502.
type providerTestRouter struct{ llmproxy.LLMRouter }

func contentChunk(text string) *schemas.BifrostStreamChunk {
	return &schemas.BifrostStreamChunk{BifrostChatResponse: &schemas.BifrostChatResponse{
		ID: "chatcmpl-1", Object: "chat.completion.chunk",
		Choices: []schemas.BifrostResponseChoice{{
			ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{Delta: &schemas.ChatStreamResponseChoiceDelta{Content: &text}},
		}},
	}}
}

func (providerTestRouter) ChatCompletionStreamRequest(*schemas.BifrostContext, *schemas.BifrostChatRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	ch := make(chan *schemas.BifrostStreamChunk, 3)
	for _, text := range []string{"Hel", "lo", "!"} {
		ch <- contentChunk(text)
	}
	close(ch)
	return ch, nil
}

func (providerTestRouter) ChatCompletionRequest(*schemas.BifrostContext, *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	status := http.StatusBadGateway
	return nil, &schemas.BifrostError{StatusCode: &status, Error: &schemas.ErrorField{Message: "upstream failed"}}
}

func TestProviderMetricsAreServedByTheGatewayComposition(t *testing.T) {
	gatewaymetrics.SetModelCatalogue([]string{"gpt-4o"})
	t.Cleanup(func() { gatewaymetrics.SetModelCatalogue(nil) })
	recorder := requestlog.New(discardSink{}, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		recorder.Stop(ctx)
	})
	mux := http.NewServeMux()
	mux.Handle("/metrics", makeMetricsHandler(gatewayMetrics()))
	mux.Handle("/llm/", api.NewRouterWithLog(llmproxy.NewHandler(providerTestRouter{}, nil, labelledTestSecret), recorder))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	const (
		streamed     = `gateway_provider_requests_total{provider="openai",outcome="success"}`
		failed       = `gateway_provider_requests_total{provider="openai",outcome="server_error"}`
		latency      = `gateway_provider_request_duration_seconds_count{provider="openai"}`
		knownModel   = `gateway_model_requests_total{provider="openai",model="gpt-4o",status_class="2xx"}`
		unknownModel = `gateway_model_requests_total{provider="openai",model="other",status_class="5xx"}`
		firstToken   = `gateway_first_token_seconds_count{provider="openai"}`
		modelLatency = `gateway_model_request_duration_seconds_count{provider="openai",model="gpt-4o"}`
		otherLatency = `gateway_model_request_duration_seconds_count{provider="openai",model="other"}`
	)
	_, before := scrape(t, srv.URL+"/metrics")

	chat := func(body string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/llm/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Elitea-Project-Id", "00000000-0000-0000-0000-000000000042")
		req.Header.Set("X-Elitea-User-Id", "00000000-0000-0000-0000-000000000007")
		llmproxy.SignIdentityHeaders(req.Header, labelledTestSecret, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "", "")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		// Read the body to its end: a streamed answer is then complete on
		// the wire before the test looks at the metrics.
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	// An admitted streamed request of a catalogue model.
	if code := chat(`{"model":"openai/gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`); code != http.StatusOK {
		t.Fatalf("the streamed request answered %d", code)
	}
	// A failed request of a model outside the catalogue.
	if code := chat(`{"model":"openai/my-private-finetune","messages":[{"role":"user","content":"hi"}]}`); code != http.StatusBadGateway {
		t.Fatalf("the failed request answered %d, want 502", code)
	}

	wants := map[string]float64{
		streamed: 1, failed: 1, latency: 2, knownModel: 1, unknownModel: 1, firstToken: 1,
		modelLatency: 1, otherLatency: 1,
	}
	// The handler records a stream's final outcome just after its last
	// chunk, which can be after the client read the end of the body: scrape
	// until every expected delta is reached, or 5 s pass, then assert.
	var (
		status int
		after  string
	)
	deadline := time.Now().Add(5 * time.Second)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		status, after = scrape(t, srv.URL+"/metrics")
		reached := status == http.StatusOK
		for series, want := range wants {
			if seriesValue(t, after, series)-seriesValue(t, before, series) < want {
				reached = false
			}
		}
		if reached || time.Now().After(deadline) {
			break
		}
		<-poll.C
	}
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d", status)
	}
	for series, want := range wants {
		if got := seriesValue(t, after, series) - seriesValue(t, before, series); got != want {
			t.Errorf("%s moved by %v, want %v", series, got, want)
		}
	}
	if strings.Contains(after, "my-private-finetune") {
		t.Error("a model outside the catalogue reached the scrape as its raw name")
	}
	for _, f := range []string{
		"gateway_provider_requests_total counter", "gateway_provider_request_duration_seconds histogram",
		"gateway_tokens_total counter", "gateway_model_requests_total counter",
		"gateway_first_token_seconds histogram", "gateway_guardrail_duration_seconds histogram",
		"gateway_model_request_duration_seconds histogram",
	} {
		if !strings.Contains(after, "# TYPE "+f) {
			t.Errorf("the scrape lacks %q", "# TYPE "+f)
		}
	}
	for _, leak := range []string{`"42"`, `"7"`, "00000000-0000-0000-0000-000000000007", "user_id", "project_id"} {
		if strings.Contains(after, leak) {
			t.Errorf("the scrape carries %q", leak)
		}
	}
}
