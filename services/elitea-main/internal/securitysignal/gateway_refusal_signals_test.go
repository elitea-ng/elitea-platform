package securitysignal

// The gateway's refusal signals (ADR-0058 E1.5, issue 2346, and E1.13,
// issue 2354) against this registry and the decoder: the detectors are
// declared with the shared confidences, a resource.* refusal names its
// gateway route as signal.api and ingest keeps it, and nothing else does.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

func TestGatewayRefusalDetectorsAreDeclared(t *testing.T) {
	r := Builtin()
	for _, d := range guardrailoutcome.RefusalDetectors() {
		c, ok := r.Confidence(d.Component, d.Name)
		if !ok || string(c) != d.Confidence {
			t.Errorf("%s/%s: declared %q (%v), want %q", d.Component, d.Name, c, ok, d.Confidence)
		}
	}
	if c, _ := r.Confidence(guardrailoutcome.AdmissionComponent, guardrailoutcome.AdmissionBudget); c != ConfidenceHigh {
		t.Errorf("a budget refusal is deterministic: %q, want high", c)
	}
	if c, _ := r.Confidence(guardrailoutcome.ProviderFilterComponent, guardrailoutcome.ProviderFilterOpenAI); c != ConfidenceMedium {
		t.Errorf("a provider filter is a classifier verdict: %q, want medium", c)
	}
	for typ, disp := range map[string]Disposition{
		"resource.rate_limited": DispositionThrottled, "resource.budget_exceeded": DispositionBlocked, "content.provider_refusal": DispositionBlocked,
	} {
		if _, err := r.DefaultSeverity(typ, disp, ""); err != nil {
			t.Errorf("the registry refuses %s/%s: %v", typ, disp, err)
		}
	}
}

func gatewayRefusalBody(t *testing.T, typ, route string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"v": 1, "event_id": "6f1d1c9e-2b6a-4f43-9d55-0f6a4c1f2e11", "type": typ, "disposition": "throttled",
		"confidence": "high", "detector": map[string]string{"component": "gateway-admission", "name": "rate_limit", "type": "rate_limit"},
		"labels": []string{"code:rate_limit_exceeded"}, "project_id": "00000000-0000-0000-0000-000000000042", "stage": "admission", "route": route,
		"time": time.Now().UTC().Format(time.RFC3339Nano), "origin": "server",
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestGatewayRefusalNamesItsRouteAsAPI: a resource.* signal whose route is
// one of the gateway's routes carries it as signal.api, and ingest keeps it
// although Main's own route table does not hold it; another type, or a route
// that is not the gateway's, carries none.
func TestGatewayRefusalNamesItsRouteAsAPI(t *testing.T) {
	const id = "6f1d1c9e-2b6a-4f43-9d55-0f6a4c1f2e11"
	in, err := DecodeGatewaySignal(GatewaySignalSubject("resource.rate_limited"), id, gatewayRefusalBody(t, "resource.rate_limited", "/llm/v1/chat/completions"))
	if err != nil {
		t.Fatal(err)
	}
	if in.API != "/llm/v1/chat/completions" || !in.gatewayAPI {
		t.Fatalf("api %q gateway %v", in.API, in.gatewayAPI)
	}
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil || p.in.API != "/llm/v1/chat/completions" || len(p.drops) != 0 {
		t.Fatalf("prepare: %v api %q drops %+v", err, p.in.API, p.drops)
	}
	// The same route from a producer of Main is not in Main's table: dropped.
	main := in
	main.gatewayAPI = false
	if p, err := ing.prepare(context.Background(), &recordingTx{}, main); err != nil || p.in.API != "" {
		t.Fatalf("a non-gateway signal kept a gateway route: %v %q", err, p.in.API)
	}
	if in, err := DecodeGatewaySignal(GatewaySignalSubject("resource.rate_limited"), id, gatewayRefusalBody(t, "resource.rate_limited", "/llm/v1/unknown")); err != nil || in.API != "" {
		t.Fatalf("an unknown route became api: %v %q", err, in.API)
	}
	if in, err := DecodeGatewaySignal(GatewaySignalSubject("content.secret"), id, gatewayRefusalBody(t, "content.secret", "/llm/v1/chat/completions")); err != nil || in.API != "" {
		t.Fatalf("a content signal carries api: %v %q", err, in.API)
	}
}
