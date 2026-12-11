package metrics

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// withCatalogue loads names for one test and restores an empty catalogue.
func withCatalogue(t *testing.T, names ...string) {
	t.Helper()
	resetModelLabels()
	SetModelCatalogue(names)
	t.Cleanup(resetModelLabels)
}

// ADR-0058 E8.22 (#2694): a model name outside the loaded catalogue is
// exported as "other", never as the raw string.
func TestUnknownModelIsOther(t *testing.T) {
	withCatalogue(t, "gpt-4o", "claude-sonnet-4")

	for model, want := range map[string]string{
		"gpt-4o": "gpt-4o", "claude-sonnet-4": "claude-sonnet-4",
		"gpt-4o-secret-finetune-for-user-42": Other, "": Other, Other: Other,
	} {
		if got := ModelLabel(model); got != want {
			t.Errorf("ModelLabel(%q) = %q, want %q", model, got, want)
		}
	}

	before := ModelRequests.Value("openai", Other, "2xx")
	beforeKnown := ModelRequests.Value("openai", "gpt-4o", "2xx")
	beforeTokens := Tokens.Value("openai", Other, "prompt")
	beforeLatency := ModelRequestDuration.Count("openai", Other)
	beforeKnownLatency := ModelRequestDuration.Count("openai", "gpt-4o")
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 200, Duration: time.Second,
		Provider: "openai", Model: "my-private-model-name", PromptTokens: 12, CompletionTokens: 3})
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 200, Duration: time.Second,
		Provider: "openai", Model: "gpt-4o", PromptTokens: 5, CompletionTokens: 7})
	if got := ModelRequests.Value("openai", Other, "2xx") - before; got != 1 {
		t.Errorf("the unknown model moved other by %d, want 1", got)
	}
	if got := ModelRequests.Value("openai", "gpt-4o", "2xx") - beforeKnown; got != 1 {
		t.Errorf("the catalogue model moved its series by %d, want 1", got)
	}
	if got := Tokens.Value("openai", Other, "prompt") - beforeTokens; got != 12 {
		t.Errorf("prompt tokens of the unknown model moved other by %d, want 12", got)
	}
	// ADR-0058 E8.16d (#3483): the latency by model takes the same bound.
	if got := ModelRequestDuration.Count("openai", Other) - beforeLatency; got != 1 {
		t.Errorf("the unknown model moved the other latency series by %d, want 1", got)
	}
	if got := ModelRequestDuration.Count("openai", "gpt-4o") - beforeKnownLatency; got != 1 {
		t.Errorf("the catalogue model moved its latency series by %d, want 1", got)
	}
	var b strings.Builder
	Write(&b)
	if strings.Contains(b.String(), "my-private-model-name") {
		t.Fatal("the raw model name became a label value")
	}
	if !strings.Contains(b.String(), `gateway_model_requests_total{provider="openai",model="gpt-4o",status_class="2xx"}`) {
		t.Errorf("the catalogue model is not served:\n%s", b.String())
	}
	if !strings.Contains(b.String(), `gateway_model_request_duration_seconds_count{provider="openai",model="gpt-4o"}`) {
		t.Errorf("the catalogue model's latency is not served:\n%s", b.String())
	}
}

// ADR-0058 E8.16d (#3483): the latency by model is served from the first
// scrape with exactly one seeded series, the other provider and the other
// model, on the coarse model buckets; no other pair exists before it is
// observed.
func TestModelLatencyIsSeededAtOtherOnly(t *testing.T) {
	fresh := newFamily(&Family{
		Name: ModelRequestDuration.Name, Kind: ModelRequestDuration.Kind, Help: ModelRequestDuration.Help,
		Labels: ModelRequestDuration.Labels, Buckets: ModelRequestDuration.Buckets, Seeded: ModelRequestDuration.Seeded,
	})
	var b strings.Builder
	fresh.Write(&b)
	body := b.String()
	if got := strings.Count(body, "gateway_model_request_duration_seconds_count{"); got != 1 {
		t.Fatalf("%d seeded latency series, want 1:\n%s", got, body)
	}
	if !strings.Contains(body, `gateway_model_request_duration_seconds_count{provider="other",model="other"} 0`) {
		t.Fatalf("the other series is not seeded:\n%s", body)
	}
	if got, want := strings.Count(body, "gateway_model_request_duration_seconds_bucket{"), len(ModelDurationBuckets)+1; got != want {
		t.Errorf("%d bucket lines, want %d", got, want)
	}
}

// resetModelLabels empties the catalogue and the admitted names (tests).
func resetModelLabels() {
	modelCatalogue.Store(nil)
	admittedModels.Lock()
	admittedModels.set = map[string]struct{}{}
	admittedModels.Unlock()
}

// The model label is bounded on the series: at most MaxCatalogueModels
// distinct names are ever admitted per process, in the order requests name
// them, and a name stays admitted when the catalogue drops it, so a churned
// catalogue cannot grow the series past the cap.
func TestModelLabelIsBoundedOnTheSeriesAndClean(t *testing.T) {
	names := []string{`bad"quote`, `back\slash`, "new\nline", strings.Repeat("x", 129)}
	for i := range MaxCatalogueModels + 10 {
		names = append(names, fmt.Sprintf("m-%04d", i))
	}
	withCatalogue(t, names...)
	for _, n := range names[:4] {
		if ModelLabel(n) != Other {
			t.Errorf("the unsafe name %q was admitted", n)
		}
	}
	// Requests name the catalogue in reverse: the first 500 named are
	// admitted, whatever their name order.
	admitted := 0
	for i := MaxCatalogueModels + 9; i >= 0; i-- {
		if ModelLabel(fmt.Sprintf("m-%04d", i)) != Other {
			admitted++
		}
	}
	if admitted != MaxCatalogueModels {
		t.Fatalf("%d names admitted, want the cap %d", admitted, MaxCatalogueModels)
	}
	if ModelLabel("m-0509") != "m-0509" || ModelLabel("m-0000") != Other {
		t.Error("admission did not follow the order requests named the models")
	}
	// The catalogue is replaced: an admitted name stays a label (its series
	// exist), a new catalogue name is other because the cap is reached.
	SetModelCatalogue([]string{"brand-new-model"})
	if ModelLabel("m-0509") != "m-0509" {
		t.Error("an admitted name lost its label when the catalogue dropped it")
	}
	if ModelLabel("brand-new-model") != Other {
		t.Error("a name past the cap was admitted")
	}
}

func TestProviderFamilies(t *testing.T) {
	for status, want := range map[int]string{200: "success", 302: "success", 429: "client_error", 502: "server_error", 0: "server_error"} {
		if got := ProviderOutcome(status); got != want {
			t.Errorf("ProviderOutcome(%d) = %q, want %q", status, got, want)
		}
	}
	before := ProviderRequests.Value("anthropic", "server_error")
	beforeOther := ProviderRequests.Value(Other, "success")
	beforeDuration := ProviderRequestDuration.Count("anthropic")
	beforeNone := ProviderRequests.Value(Other, "client_error")
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 502, Duration: time.Second, Provider: "anthropic", Model: "x"})
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 200, Duration: time.Second, Provider: "my-custom-provider", Model: "x"})
	// A request refused before a provider was resolved counts in no
	// provider family.
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 403, Duration: time.Second})
	if got := ProviderRequests.Value("anthropic", "server_error") - before; got != 1 {
		t.Errorf("anthropic server_error moved by %d, want 1", got)
	}
	if got := ProviderRequests.Value(Other, "success") - beforeOther; got != 1 {
		t.Errorf("a custom provider moved other by %d, want 1", got)
	}
	if got := ProviderRequestDuration.Count("anthropic") - beforeDuration; got != 1 {
		t.Errorf("the anthropic latency series moved by %d, want 1", got)
	}
	if got := ProviderRequests.Value(Other, "client_error") - beforeNone; got != 0 {
		t.Errorf("a request with no provider moved a provider series by %d", got)
	}

	beforeTTFT := FirstToken.Count("openai")
	ObserveFirstToken("openai", 300*time.Millisecond)
	if got := FirstToken.Count("openai") - beforeTTFT; got != 1 {
		t.Errorf("time to first token moved by %d, want 1", got)
	}
}

func TestAdmissionTimeRidesTheContext(t *testing.T) {
	if !AdmittedAt(context.Background()).IsZero() {
		t.Fatal("a context with no admission has an admission time")
	}
	at := time.Unix(1700000000, 0)
	if got := AdmittedAt(WithAdmission(context.Background(), at)); !got.Equal(at) {
		t.Fatalf("AdmittedAt = %v, want %v", got, at)
	}
}
