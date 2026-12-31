package metrics

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// forbidden are label names that would name an identity: never on any
// gateway family.
var forbidden = []string{"user", "user_id", "project", "project_id", "agent", "agent_id", "application", "tenant", "execution"}

// The closed label names of each family. A family that gains a label, or a
// label outside this table, fails here.
var closedLabels = map[string][]string{
	"gateway_requests_total":                       {"route_class", "status_class"},
	"gateway_request_duration_seconds":             {"route_class"},
	"gateway_refusals_total":                       {"reason"},
	"gateway_guardrail_outcomes_total":             {"stage", "outcome"},
	"gateway_security_signal_publish_failed_total": {"type", "stream"},
	// The per-run verdict cache (ADR-0058 E1.17): no label at all.
	"gateway_guardrail_verdict_cache_hits_total":      nil,
	"gateway_guardrail_verdict_cache_misses_total":    nil,
	"gateway_guardrail_verdict_cache_evictions_total": nil,
	// The desktop assembler signature (ADR-0058 E9.11a).
	"gateway_assembler_signature_total": {"result"},
	// ADR-0058 E8.22 (#2694): provider (closed), model (the configured
	// catalogue, else other), kind, outcome, status class and stage.
	"gateway_provider_requests_total":           {"provider", "outcome"},
	"gateway_provider_request_duration_seconds": {"provider"},
	"gateway_tokens_total":                      {"provider", "model", "kind"},
	"gateway_model_requests_total":              {"provider", "model", "status_class"},
	"gateway_first_token_seconds":               {"provider"},
	"gateway_guardrail_duration_seconds":        {"stage"},
	// ADR-0058 E8.16d (#3483): latency by provider and model.
	"gateway_model_request_duration_seconds": {"provider", "model"},
	// Issue #2974: the provider credential resolution.
	"gateway_credential_resolve_duration_seconds": {"rpc"},
	"gateway_credential_cache_hits_total":         nil,
	"gateway_credential_cache_misses_total":       nil,
	"gateway_credential_refusals_total":           {"code"},
	// Issue #4851: the model rows hidden by an older row of one name.
	"gateway_model_duplicate_names_total": nil,
	// Issue #3515: the credential change events.
	"gateway_credential_change_events_total": {"outcome"},
	// Issue #3719: the plain-text credential rows the gateway selected.
	"elitea_gateway_literal_credentials_total": {"outcome"},
}

func TestNoFamilyHasAnIdentityOrUnlistedLabel(t *testing.T) {
	// Move every family, also with values outside the closed sets.
	ObserveRequest(RequestFacts{RouteClass: "/llm/v1/chat/completions?user=7", Status: 403, ErrorCode: "project 42 refused", Duration: time.Second,
		Verdicts: []Verdict{{Stage: "input", Outcome: "error_open"}, {Stage: "tool", Outcome: "exploded"}}})
	SignalPublishFailed.Inc("user.42", "signal")
	IncSignalPublishFailed("user.43")
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 200, Duration: time.Second,
		Provider: "tenant-7-provider", Model: "project-42-model", PromptTokens: 3, CompletionTokens: 4})
	ObserveFirstToken("user-9-provider", time.Second)
	ObserveGuardrail("execution-5", time.Second)

	if len(Families()) != len(closedLabels) {
		t.Fatalf("%d families, %d in the closed table", len(Families()), len(closedLabels))
	}
	for _, f := range Families() {
		want, ok := closedLabels[f.Name]
		if !ok {
			t.Fatalf("family %s is not in the closed table", f.Name)
		}
		var names []string
		for _, l := range f.Labels {
			names = append(names, l.Name)
			if slices.Contains(forbidden, l.Name) {
				t.Errorf("%s has the identity label %s", f.Name, l.Name)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s labels %v, want %v", f.Name, names, want)
		}
	}

	var b strings.Builder
	Write(&b)
	body := b.String()
	line := regexp.MustCompile(`^([a-z_]+)(?:\{([^}]*)\})? \S+$`)
	pair := regexp.MustCompile(`([a-z_]+)="([^"]*)"`)
	for _, l := range strings.Split(strings.TrimSpace(body), "\n") {
		if strings.HasPrefix(l, "#") {
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("unreadable line %q", l)
		}
		family := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(m[1], "_bucket"), "_sum"), "_count")
		allowed := append(slices.Clone(closedLabels[family]), "le")
		for _, kv := range pair.FindAllStringSubmatch(m[2], -1) {
			if slices.Contains(forbidden, kv[1]) || !slices.Contains(allowed, kv[1]) {
				t.Errorf("line %q has the label %s outside the closed set", l, kv[1])
			}
		}
	}
	for _, leak := range []string{"?user", "project 42", "tool", "exploded", "user.42", "user.43", "/llm/",
		"tenant-7-provider", "project-42-model", "user-9-provider", "execution-5"} {
		if strings.Contains(body, leak) {
			t.Errorf("a raw value %q reached the output", leak)
		}
	}
}

func TestUnknownRefusalIsOther(t *testing.T) {
	for code, want := range map[string]string{
		"guardrail_blocked": "guardrail_blocked", "guardrail_unavailable": "guardrail_unavailable",
		"rate_limit_exceeded": "rate_limited", "budget_exceeded": "budget_exceeded",
		"insufficient_quota": "budget_exceeded", "member_budget_exceeded": "budget_exceeded",
		"model_not_permitted": "model_not_allowed", "loop_breaker_open": "loop_breaker",
		"circular_routing_detected": "loop_breaker", RefusalCodeIdentitySignature: "identity_refused",
		"unauthenticated": Other, "forbidden": Other,
		"some_provider_error_type": Other, "": Other, "rate_limit_error": Other,
	} {
		if got := RefusalReason(code); got != want {
			t.Errorf("RefusalReason(%q) = %q, want %q", code, got, want)
		}
	}
	before := Refusals.Value(Other)
	ObserveRequest(RequestFacts{RouteClass: "inference", Status: 502, ErrorCode: "brand_new_error_type"})
	if got := Refusals.Value(Other) - before; got != 1 {
		t.Fatalf("an unknown refusal moved other by %d, want 1", got)
	}
	var b strings.Builder
	Refusals.Write(&b)
	if strings.Contains(b.String(), "brand_new_error_type") {
		t.Fatal("the raw error type became a label value")
	}
	for _, want := range []string{`gateway_requests_total{route_class="inference",status_class="other"}`, `gateway_security_signal_publish_failed_total{type="other",stream="signal"}`, `gateway_guardrail_outcomes_total{stage="other",outcome="other"}`} {
		var all strings.Builder
		Write(&all)
		if !strings.Contains(all.String(), want) {
			t.Errorf("%s is not served from the first scrape", want)
		}
	}
	for _, r := range RefusalReasons {
		if !strings.Contains(b.String(), `reason="`+r+`"`) {
			t.Errorf("reason %q is not served from the first scrape", r)
		}
	}
}

func TestStatusClassAndHistogram(t *testing.T) {
	for status, want := range map[int]string{200: "2xx", 302: "3xx", 429: "4xx", 503: "5xx", 101: Other, 0: Other} {
		if got := StatusClass(status); got != want {
			t.Errorf("StatusClass(%d) = %q, want %q", status, got, want)
		}
	}
	f := newFamily(&Family{Name: "test_seconds", Kind: "histogram", Help: "h", Labels: []Label{{Name: "route_class", Values: RouteClasses}}, Buckets: []float64{1, 10}})
	f.Observe(0.5, "inference")
	f.Observe(5, "inference")
	f.Observe(50, "inference")
	var b strings.Builder
	f.Write(&b)
	for _, want := range []string{
		`test_seconds_bucket{route_class="inference",le="1"} 1`,
		`test_seconds_bucket{route_class="inference",le="10"} 2`,
		`test_seconds_bucket{route_class="inference",le="+Inf"} 3`,
		`test_seconds_sum{route_class="inference"} 55.5`,
		`test_seconds_count{route_class="inference"} 3`,
		`test_seconds_count{route_class="metered"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("histogram lacks %q:\n%s", want, b.String())
		}
	}
}

// The stream label of the refused-publish counter (ADR-0058 E1.20a, #2569)
// has exactly the two values signal and volume, never "other", and each
// type is counted under the stream its route sends it to.
func TestPublishFailedStreamLabelHasExactlyTwoValues(t *testing.T) {
	// Seeded at zero: each type on the one stream it routes to, never on
	// the other.
	fresh := newFamily(&Family{Name: "x", Kind: "counter", Labels: SignalPublishFailed.Labels, Seeded: SignalPublishFailed.Seeded})
	var seeded strings.Builder
	fresh.Write(&seeded)
	for _, line := range []string{`type="resource.rate_limited",stream="signal"`, `type="content.prompt_injection",stream="volume"`} {
		if strings.Contains(seeded.String(), line) {
			t.Errorf("a series the route table never counts is served: %s", line)
		}
	}
	for _, line := range []string{`type="resource.rate_limited",stream="volume"} 0`, `type="content.prompt_injection",stream="signal"} 0`,
		`type="other",stream="signal"} 0`, `type="other",stream="volume"} 0`} {
		if !strings.Contains(seeded.String(), line) {
			t.Errorf("%s is not served at zero:\n%s", line, seeded.String())
		}
	}
	before := map[string]uint64{}
	for _, ty := range SignalTypes {
		before[ty] = SignalPublishFailedValue(ty)
		IncSignalPublishFailed(ty)
	}
	IncSignalPublishFailed("resource.not_a_type")
	IncSignalPublishFailed("not a type at all")
	for _, ty := range SignalTypes {
		if got := SignalPublishFailedValue(ty) - before[ty]; got != 1 {
			t.Errorf("%s moved by %d, want 1", ty, got)
		}
	}
	if got := SignalPublishFailed.Value("resource.rate_limited", "volume"); got == 0 {
		t.Error("resource.rate_limited is not counted under the volume stream")
	}
	if got := SignalPublishFailed.Value("content.prompt_injection", "volume"); got != 0 {
		t.Error("a content type was counted under the volume stream")
	}
	var b strings.Builder
	SignalPublishFailed.Write(&b)
	values := map[string]bool{}
	for _, m := range regexp.MustCompile(`stream="([^"]*)"`).FindAllStringSubmatch(b.String(), -1) {
		values[m[1]] = true
	}
	if len(values) != 2 || !values["signal"] || !values["volume"] {
		t.Fatalf("stream label values %v, want exactly signal and volume:\n%s", values, b.String())
	}
}
