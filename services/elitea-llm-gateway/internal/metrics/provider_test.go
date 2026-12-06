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
	SetModelCatalogue(names)
	t.Cleanup(func() { modelCatalogue.Store(nil) })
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
	var b strings.Builder
	Write(&b)
	if strings.Contains(b.String(), "my-private-model-name") {
		t.Fatal("the raw model name became a label value")
	}
	if !strings.Contains(b.String(), `gateway_model_requests_total{provider="openai",model="gpt-4o",status_class="2xx"}`) {
		t.Errorf("the catalogue model is not served:\n%s", b.String())
	}
}

func TestModelCatalogueIsBoundedAndClean(t *testing.T) {
	names := []string{`bad"quote`, `back\slash`, "new\nline", strings.Repeat("x", 129), "ok-model"}
	for i := range MaxCatalogueModels + 10 {
		names = append(names, fmt.Sprintf("m-%04d", i))
	}
	withCatalogue(t, names...)
	if n := len(*modelCatalogue.Load()); n != MaxCatalogueModels {
		t.Fatalf("kept %d names, want the cap %d", n, MaxCatalogueModels)
	}
	for _, n := range names[:4] {
		if ModelLabel(n) != Other {
			t.Errorf("the unsafe name %q was admitted", n)
		}
	}
	// Name order: the first names are kept, the last are not.
	if ModelLabel("m-0000") != "m-0000" || ModelLabel("ok-model") != Other {
		t.Errorf("the cap did not keep the first names in name order")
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
