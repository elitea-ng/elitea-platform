package guardrailoutcome

import "testing"

func TestRefusalDetectorsAreUniqueAndConfident(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range RefusalDetectors() {
		key := d.Component + "/" + d.Name
		if seen[key] {
			t.Errorf("%s is declared twice", key)
		}
		seen[key] = true
		if ConfidenceRank(d.Confidence) == 0 {
			t.Errorf("%s has no confidence", key)
		}
		if c, ok := RefusalConfidence(d.Component, d.Name); !ok || c != d.Confidence {
			t.Errorf("%s: RefusalConfidence %q %v", key, c, ok)
		}
	}
	if _, ok := RefusalConfidence(AdmissionComponent, "unknown"); ok {
		t.Error("an undeclared detector has a confidence")
	}
}

func TestGatewayRoutesAreUniqueTemplates(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range GatewayRoutes() {
		if seen[r] || len(r) == 0 || r[0] != '/' {
			t.Errorf("route %q is a duplicate or not a template", r)
		}
		seen[r] = true
	}
	if !IsGatewayRoute("/llm/v1/chat/completions") || IsGatewayRoute("/llm/v1/chat/completions/x") {
		t.Error("IsGatewayRoute")
	}
}
