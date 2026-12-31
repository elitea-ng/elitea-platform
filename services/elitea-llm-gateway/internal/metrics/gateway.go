package metrics

import (
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
)

// The closed label sets (owner decisions 2026-12-04).
var (
	// RouteClasses are the route classes of internal/api's route class
	// list (inference, metered, other); a request that matched no route is
	// "other".
	RouteClasses = []string{"inference", "metered", "other"}
	// StatusClasses are the response status classes; any other status (101
	// of a realtime upgrade, a status the handler never wrote) is "other".
	StatusClasses = []string{"2xx", "3xx", "4xx", "5xx"}
	// RefusalReasons are the reasons of gateway_refusals_total.
	RefusalReasons = []string{
		"guardrail_blocked", "guardrail_unavailable", "rate_limited", "budget_exceeded",
		"model_not_allowed", "loop_breaker", "identity_refused", Other,
	}
	// GuardrailStages are the guardrail stages.
	GuardrailStages = []string{"input", "output"}
	// SignalTypes are the security signal types the gateway publishes
	// (ADR-0058 section 4): the verdict types and the gateway's own
	// refusals. Any other type is "other".
	SignalTypes = []string{
		guardrailoutcome.SignalSecret, guardrailoutcome.SignalPII,
		guardrailoutcome.SignalPolicyViolation, guardrailoutcome.SignalGuardrailUnavailable,
		"content.prompt_injection", "content.provider_refusal",
		"resource.rate_limited", "resource.budget_exceeded",
		"access.authn_failed", "egress.host_refused",
	}
	// SignalStreams are the two security signal streams (ADR-0058 E1.20a,
	// #2569): natsconn.SecuritySignalStreamFor answers one of them for every
	// type, so the stream label has no "other".
	SignalStreams = []string{natsconn.SecuritySignalStreamLabel, natsconn.SecuritySignalVolumeStreamLabel}
)

// refusalByCode maps a gateway error code (the request log's error_code)
// to its refusal reason. A code not here is "other".
var refusalByCode = map[string]string{
	gatewaycodes.CodeGuardrailBlocked:     "guardrail_blocked",
	gatewaycodes.CodeGuardrailUnavailable: "guardrail_unavailable",
	gatewaycodes.CodeRateLimitExceeded:    "rate_limited",
	gatewaycodes.CodeBudgetExceeded:       "budget_exceeded",
	// The budget gate's project and member ceilings (budget_gate.go);
	// insufficient_quota is also what a provider's own quota refusal maps
	// to, and it is a budget refusal either way.
	"insufficient_quota":               "budget_exceeded",
	"project_budget_exceeded":          "budget_exceeded",
	"member_budget_exceeded":           "budget_exceeded",
	gatewaycodes.CodeModelNotPermitted: "model_not_allowed",
	gatewaycodes.CodeLoopBreaker:       "loop_breaker",
	gatewaycodes.CodeCircularRouting:   "loop_breaker",
	RefusalCodeIdentitySignature:       "identity_refused",
	gatewaycodes.CodeUserIDUnreadable:  "identity_refused",
}

// RefusalCodeIdentitySignature is the refusal code a handler names when the
// identity signature of a request did not verify (llmproxy
// writeIdentityRefusal). It is internal: the response body is unchanged,
// and no other refusal maps to identity_refused.
const RefusalCodeIdentitySignature = "identity_signature_invalid"

// RequestDurationBuckets are the fixed upper bounds (seconds) of
// gateway_request_duration_seconds: model calls and streams are long, so
// the buckets reach five minutes.
var RequestDurationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}

// The families.
var (
	Requests = newFamily(&Family{
		Name: "gateway_requests_total", Kind: "counter",
		Help:   "Requests the gateway answered on /llm, by route class (inference, metered, other) and status class (2xx, 3xx, 4xx, 5xx, other).",
		Labels: []Label{{Name: "route_class", Values: RouteClasses}, {Name: "status_class", Values: StatusClasses}},
	})
	RequestDuration = newFamily(&Family{
		Name: "gateway_request_duration_seconds", Kind: "histogram",
		Help:    "Time from admission to the end of the response of a /llm request, streams included, by route class.",
		Labels:  []Label{{Name: "route_class", Values: RouteClasses}},
		Buckets: RequestDurationBuckets,
	})
	Refusals = newFamily(&Family{
		Name: "gateway_refusals_total", Kind: "counter",
		Help:   "Requests answered with a 4xx or 5xx status, by reason mapped from the gateway error code; other holds every code without a reason, provider errors included.",
		Labels: []Label{{Name: "reason", Values: RefusalReasons}},
	})
	GuardrailOutcomes = newFamily(&Family{
		Name: "gateway_guardrail_outcomes_total", Kind: "counter",
		Help:   "Guardrail detector outcomes, by stage (input, output) and outcome (pass, flagged, warned, masked, blocked, error_open, error_closed). error_open is a detector that failed on a fail-open entry: the request was served uninspected by it.",
		Labels: []Label{{Name: "stage", Values: GuardrailStages}, {Name: "outcome", Values: guardrailoutcome.Outcomes()}},
	})
	SignalPublishFailed = newFamily(&Family{
		Name: "gateway_security_signal_publish_failed_total", Kind: "counter",
		Help:   "Security signals not published, by signal type and the stream the type routes to (signal, volume): the stream refused the publish (full, no permission), the publish failed (no NATS connection, a timeout), or signing is off. For content.provider_refusal, edge identity refusals and gateway egress refusals this is the only record.",
		Labels: []Label{{Name: "type", Values: SignalTypes}, {Name: "stream", Values: SignalStreams, Exhaustive: true}},
		// A type is served at zero on the one stream it routes to; "other"
		// (a type outside the closed set) on both.
		Seeded: func(v []string) bool { return v[0] == Other || natsconn.SecuritySignalStreamFor(v[0]) == v[1] },
	})
)

// The per-run guardrail verdict cache (internal/guardrail/verdictcache.go,
// ADR-0058 E1.17): label-free counters, so no user, project, agent or run
// can become a series.
var (
	GuardrailVerdictCacheHits = newFamily(&Family{
		Name: "gateway_guardrail_verdict_cache_hits_total", Kind: "counter",
		Help: "Untrusted parts whose detector result the per-run verdict cache served: the detector did not run on them again in that run.",
	})
	GuardrailVerdictCacheMisses = newFamily(&Family{
		Name: "gateway_guardrail_verdict_cache_misses_total", Kind: "counter",
		Help: "Untrusted parts with a cache key that the per-run verdict cache did not hold, or that were scanned again beside a new part: the detector ran on them.",
	})
	GuardrailVerdictCacheEvictions = newFamily(&Family{
		Name: "gateway_guardrail_verdict_cache_evictions_total", Kind: "counter",
		Help: "Cached detector results dropped by a bound of the per-run verdict cache (runs, bytes, parts per run, idle time). An eviction only costs a scan.",
	})
)

// AssemblerSignatureResults are the results of checking a desktop
// assembler signature (ADR-0058 E9.11a, llmproxy/assembler_signature.go):
// ok, missing (no signature or no part kinds), invalid (it does not verify
// or is malformed) and no_key (no usable key beside the desktop tuple).
var AssemblerSignatureResults = []string{"ok", "missing", "invalid", "no_key"}

// AssemblerSignature counts the desktop assembler signatures the gateway
// checked, by result. Only a request whose verified tuple names a desktop
// assembler is counted.
var AssemblerSignature = newFamily(&Family{
	Name: "gateway_assembler_signature_total", Kind: "counter",
	Help:   "Desktop requests whose assembler signature the gateway checked, by result: ok (attested), missing, invalid or no_key. Every result but ok is served as the caller's text.",
	Labels: []Label{{Name: "result", Values: AssemblerSignatureResults, Exhaustive: true}},
})

// IncSignalPublishFailed counts one security signal not published: its type
// (closed set SignalTypes) and the stream the route table sends it to, which
// is always one of SignalStreams.
func IncSignalPublishFailed(signalType string) {
	SignalPublishFailed.Inc(signalType, natsconn.SecuritySignalStreamFor(signalType))
}

// AddSignalPublishFailed counts n signals of one type not published (a
// folded message stands for its count; ADR-0058 E1.20b).
func AddSignalPublishFailed(signalType string, n uint64) {
	SignalPublishFailed.Add(n, signalType, natsconn.SecuritySignalStreamFor(signalType))
}

// SignalPublishFailedValue is the count of one type (tests).
func SignalPublishFailedValue(signalType string) uint64 {
	return SignalPublishFailed.Value(signalType, natsconn.SecuritySignalStreamFor(signalType))
}

// Families lists every labelled family /metrics serves, in order.
func Families() []*Family {
	return []*Family{Requests, RequestDuration, Refusals, GuardrailOutcomes, SignalPublishFailed,
		GuardrailVerdictCacheHits, GuardrailVerdictCacheMisses, GuardrailVerdictCacheEvictions,
		// ADR-0058 E9.11a (llmproxy/assembler_signature.go).
		AssemblerSignature,
		// ADR-0058 E8.22 (provider.go).
		ProviderRequests, ProviderRequestDuration, Tokens, ModelRequests, FirstToken, GuardrailDuration,
		// ADR-0058 E8.16d (provider.go).
		ModelRequestDuration,
		// Issue #2974 (credential.go).
		CredentialResolveDuration, CredentialCacheHits, CredentialCacheMisses, CredentialRefusals,
		CredentialChangeEvents, LiteralCredentials,
		// Issue #4851 (credential.go).
		ModelDuplicateNames}
}

// Write appends every family.
func Write(b *strings.Builder) {
	for _, f := range Families() {
		f.Write(b)
	}
}

// StatusClass maps a status to its class.
func StatusClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500 && status < 600:
		return "5xx"
	}
	return Other
}

// RefusalReason maps a gateway error code to its refusal reason; an
// unknown code is "other", never the code itself.
func RefusalReason(errorCode string) string {
	if r, ok := refusalByCode[errorCode]; ok {
		return r
	}
	return Other
}

// Verdict is one guardrail verdict's bounded facts.
type Verdict struct{ Stage, Outcome string }

// RequestFacts are the final facts of one request, taken where its
// request-log row is sealed.
type RequestFacts struct {
	RouteClass string
	Status     int
	ErrorCode  string
	Duration   time.Duration
	Verdicts   []Verdict
	// Provider and Model are what served the request (the request log's
	// provider and model; empty when no provider was resolved), and the
	// token counts the request log records (ADR-0058 E8.22).
	Provider, Model                string
	PromptTokens, CompletionTokens int64
}

// ObserveRequest counts one finished request: requests, latency, a refusal
// (status 400 or above), its guardrail outcomes and, when it resolved a
// provider, the provider, model and token families.
func ObserveRequest(f RequestFacts) {
	observeProvider(f)
	Requests.Inc(f.RouteClass, StatusClass(f.Status))
	RequestDuration.Observe(f.Duration.Seconds(), f.RouteClass)
	if f.Status >= 400 {
		Refusals.Inc(RefusalReason(f.ErrorCode))
	}
	for _, v := range f.Verdicts {
		GuardrailOutcomes.Inc(v.Stage, v.Outcome)
	}
}
