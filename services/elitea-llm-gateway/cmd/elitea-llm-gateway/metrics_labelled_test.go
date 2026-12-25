package main

// ADR-0058 E1.10a (#2351): requests, latency and refusals by reason are
// served on /metrics by the gateway composition: the real router (with the
// request log middleware and the pinned route classes) and the real
// metrics route, over HTTP.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

var labelledTestSecret = []byte("labelled-metrics-identity-secret-0123456789")

// chatOnlyRouter answers a unary chat completion; nothing else is called.
type chatOnlyRouter struct{ llmproxy.LLMRouter }

func (chatOnlyRouter) ChatCompletionRequest(*schemas.BifrostContext, *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	return &schemas.BifrostChatResponse{ID: "chat"}, nil
}

type discardSink struct{}

func (discardSink) WriteBatch(context.Context, []requestlog.Record) error { return nil }
func (discardSink) Prune(context.Context, time.Time) (int64, error)       { return 0, nil }

// seriesValue reads one series' value from a scrape (0 when absent).
func seriesValue(t *testing.T, body, series string) float64 {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`).FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLabelledMetricsAreServedByTheGatewayComposition(t *testing.T) {
	recorder := requestlog.New(discardSink{}, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		recorder.Stop(ctx)
	})
	mux := http.NewServeMux()
	mux.Handle("/metrics", makeMetricsHandler(gatewayMetrics()))
	mux.Handle("/llm/", api.NewRouterWithLog(llmproxy.NewHandler(chatOnlyRouter{}, nil, labelledTestSecret), recorder))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	const (
		admitted   = `gateway_requests_total{route_class="inference",status_class="2xx"}`
		refused    = `gateway_requests_total{route_class="inference",status_class="4xx"}`
		latency    = `gateway_request_duration_seconds_count{route_class="inference"}`
		identity   = `gateway_refusals_total{reason="identity_refused"}`
		otherClass = `gateway_requests_total{route_class="other",status_class="4xx"}`
	)
	_, before := scrape(t, srv.URL+"/metrics")

	chat := func(sign bool) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/llm/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Elitea-Project-Id", "00000000-0000-0000-0000-000000000042")
		req.Header.Set("X-Elitea-User-Id", "00000000-0000-0000-0000-000000000007")
		if sign {
			llmproxy.SignIdentityHeaders(req.Header, labelledTestSecret, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "", "")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := chat(true); code != http.StatusOK {
		t.Fatalf("the admitted request answered %d", code)
	}
	if code := chat(false); code != http.StatusForbidden {
		t.Fatalf("the unsigned request answered %d, want 403", code)
	}
	// A route the gateway does not mount: class other, never its path.
	resp, err := http.Post(srv.URL+"/llm/v1/no-such-route/42", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	status, after := scrape(t, srv.URL+"/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics = %d", status)
	}
	for series, want := range map[string]float64{admitted: 1, refused: 1, latency: 2, identity: 1} {
		if got := seriesValue(t, after, series) - seriesValue(t, before, series); got != want {
			t.Errorf("%s moved by %v, want %v", series, got, want)
		}
	}
	if seriesValue(t, after, otherClass)-seriesValue(t, before, otherClass) < 1 {
		t.Errorf("the unmatched request was not counted as route class other")
	}
	for _, leak := range []string{"no-such-route", "chat/completions", `"42"`, `"7"`} {
		if strings.Contains(after, leak) {
			t.Errorf("the scrape carries %q", leak)
		}
	}
	for _, want := range []string{"# TYPE gateway_request_duration_seconds histogram", "# TYPE gateway_refusals_total counter"} {
		if !strings.Contains(after, want) {
			t.Errorf("the scrape lacks %q", want)
		}
	}
}
