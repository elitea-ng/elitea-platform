package metrics

import (
	"context"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

// The provider, model, token, time-to-first-token and guardrail latency
// families (ADR-0058 section 11, story E8.22, issue 2694). The same rule as
// every other family here: each label is a closed set (the model label is
// the configured model catalogue), anything else is "other", and no label
// names a user, key, project, agent, application, tenant, execution or any
// prompt content.

// Providers are the provider label values: bifrost's built-in providers, a
// closed set compiled into the gateway. A custom provider name or a
// metered tool vendor is "other".
var Providers = func() []string {
	out := make([]string, 0, len(schemas.StandardProviders))
	for _, p := range schemas.StandardProviders {
		out = append(out, string(p))
	}
	sort.Strings(out)
	return out
}()

// ProviderOutcomes are the outcome label values of
// gateway_provider_requests_total: success (status below 400), client_error
// (4xx: refusals and caller errors) and server_error (5xx and a status the
// handler never wrote).
var ProviderOutcomes = []string{"success", "client_error", "server_error"}

// TokenKinds are the kind label values of gateway_tokens_total.
var TokenKinds = []string{"prompt", "completion"}

// MaxCatalogueModels bounds the model label: at most this many catalogue
// model names are admitted (the first in name order); every other model is
// "other". The model set is gateway.gateway_models, configured by an
// administrator, so the bound is the catalogue size up to this cap.
const MaxCatalogueModels = 500

// maxModelLabelBytes bounds one admitted model name.
const maxModelLabelBytes = 128

// modelCatalogue is the admitted model names; nil until the first load, so
// every model is "other" before it.
var modelCatalogue atomic.Pointer[map[string]struct{}]

// SetModelCatalogue replaces the admitted model names with names (the
// model_name values of gateway.gateway_models). A name longer than 128 bytes
// or with a byte outside printable ASCII, a quote or a backslash is left
// out; at most MaxCatalogueModels names are kept, in name order. It answers
// how many were kept.
func SetModelCatalogue(names []string) int {
	kept := make([]string, 0, len(names))
	for _, n := range names {
		if validModelLabel(n) {
			kept = append(kept, n)
		}
	}
	sort.Strings(kept)
	kept = slices.Compact(kept)
	if len(kept) > MaxCatalogueModels {
		kept = kept[:MaxCatalogueModels]
	}
	set := make(map[string]struct{}, len(kept))
	for _, n := range kept {
		set[n] = struct{}{}
	}
	modelCatalogue.Store(&set)
	return len(kept)
}

func validModelLabel(n string) bool {
	if n == "" || n == Other || len(n) > maxModelLabelBytes {
		return false
	}
	for i := range len(n) {
		c := n[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// inCatalogue reports whether model is an admitted catalogue model.
func inCatalogue(model string) bool {
	set := modelCatalogue.Load()
	if set == nil {
		return false
	}
	_, ok := (*set)[model]
	return ok
}

// ModelLabel is the model label value of model: the name itself when it is
// in the loaded catalogue, "other" otherwise.
func ModelLabel(model string) string {
	if inCatalogue(model) {
		return model
	}
	return Other
}

// ProviderDurationBuckets are the upper bounds (seconds) of
// gateway_provider_request_duration_seconds: the request buckets.
var ProviderDurationBuckets = RequestDurationBuckets

// FirstTokenBuckets are the upper bounds (seconds) of
// gateway_first_token_seconds.
var FirstTokenBuckets = []float64{0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 20, 30, 60}

// GuardrailDurationBuckets are the upper bounds (seconds) of
// gateway_guardrail_duration_seconds: a detector run is milliseconds to a
// few seconds (a row's timeout bounds it).
var GuardrailDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// providerSeed serves only the "other" provider at zero: seeding all forty
// providers would put hundreds of zero series on every scrape for providers
// a deployment never configures. A provider's series appears on its first
// request.
func providerSeed(values []string) bool { return values[0] == Other }

// providerLabel and modelLabel are the two labels shared below.
var (
	providerLabel = Label{Name: "provider", Values: Providers}
	modelLabel    = Label{Name: "model", Admit: inCatalogue}
)

// The families.
var (
	ProviderRequests = newFamily(&Family{
		Name: "gateway_provider_requests_total", Kind: "counter",
		Help:   "Requests on /llm that resolved a provider, by provider (built-in providers; other) and outcome (success below 400, client_error 4xx, server_error 5xx or no status). A request refused before a provider was resolved is not counted here.",
		Labels: []Label{providerLabel, {Name: "outcome", Values: ProviderOutcomes}},
		Seeded: providerSeed,
	})
	ProviderRequestDuration = newFamily(&Family{
		Name: "gateway_provider_request_duration_seconds", Kind: "histogram",
		Help:    "Time from admission to the end of the response of a /llm request that resolved a provider, streams included, by provider.",
		Labels:  []Label{providerLabel},
		Buckets: ProviderDurationBuckets,
		Seeded:  providerSeed,
	})
	Tokens = newFamily(&Family{
		Name: "gateway_tokens_total", Kind: "counter",
		Help:   "Tokens of /llm requests as the request log records them, by provider, model (a model of the configured catalogue gateway_models; any other is other) and kind (prompt, completion).",
		Labels: []Label{providerLabel, modelLabel, {Name: "kind", Values: TokenKinds}},
		Seeded: providerSeed,
	})
	ModelRequests = newFamily(&Family{
		Name: "gateway_model_requests_total", Kind: "counter",
		Help:   "Requests on /llm that resolved a provider, by provider, model (a model of the configured catalogue gateway_models; any other is other) and status class (2xx, 3xx, 4xx, 5xx, other).",
		Labels: []Label{providerLabel, modelLabel, {Name: "status_class", Values: StatusClasses}},
		Seeded: providerSeed,
	})
	FirstToken = newFamily(&Family{
		Name: "gateway_first_token_seconds", Kind: "histogram",
		Help:    "Time to first token of a streamed /llm response: from request admission to the first content chunk written to the caller (the first relayed delta of the SSE loop). A buffered response records none.",
		Labels:  []Label{providerLabel},
		Buckets: FirstTokenBuckets,
		Seeded:  providerSeed,
	})
	GuardrailDuration = newFamily(&Family{
		Name: "gateway_guardrail_duration_seconds", Kind: "histogram",
		Help:    "Time one guardrail check took, by stage (input: the request; output: the answer or one window of a streamed answer): every row and detector that ran on that content, in order. A check that ran no detector records none.",
		Labels:  []Label{{Name: "stage", Values: GuardrailStages}},
		Buckets: GuardrailDurationBuckets,
	})
)

// ProviderOutcome maps a status to its provider outcome.
func ProviderOutcome(status int) string {
	switch {
	case status > 0 && status < 400:
		return "success"
	case status >= 400 && status < 500:
		return "client_error"
	}
	return "server_error"
}

// observeProvider counts the provider, model and token families of one
// finished request; a request with no provider counts none.
func observeProvider(f RequestFacts) {
	if f.Provider == "" {
		return
	}
	ProviderRequests.Inc(f.Provider, ProviderOutcome(f.Status))
	ProviderRequestDuration.Observe(f.Duration.Seconds(), f.Provider)
	ModelRequests.Inc(f.Provider, f.Model, StatusClass(f.Status))
	if f.PromptTokens > 0 {
		Tokens.Add(uint64(f.PromptTokens), f.Provider, f.Model, "prompt")
	}
	if f.CompletionTokens > 0 {
		Tokens.Add(uint64(f.CompletionTokens), f.Provider, f.Model, "completion")
	}
}

// ObserveFirstToken records one streamed response's time to first token.
// The SSE loops call it once, at the first content chunk they relay
// (llmproxy streamSettler.relayed); nothing else does.
func ObserveFirstToken(provider string, d time.Duration) {
	FirstToken.Observe(d.Seconds(), provider)
}

// ObserveGuardrail records one guardrail check of stage.
func ObserveGuardrail(stage string, d time.Duration) {
	GuardrailDuration.Observe(d.Seconds(), stage)
}

// admissionKey is the context key of the request's admission time.
type admissionKey struct{}

// WithAdmission records the request's admission time on ctx: the request
// log middleware sets it where it starts timing the request, so time to
// first token and the request duration share one start.
func WithAdmission(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, admissionKey{}, at)
}

// AdmittedAt is the admission time WithAdmission recorded, zero when none.
func AdmittedAt(ctx context.Context) time.Time {
	if ctx == nil {
		return time.Time{}
	}
	at, _ := ctx.Value(admissionKey{}).(time.Time)
	return at
}
