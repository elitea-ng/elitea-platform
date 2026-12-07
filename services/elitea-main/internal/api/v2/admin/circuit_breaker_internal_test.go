package admin

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The circuit breaker section lists the fifth rule (ADR-0058 E3.10) once
// per risk tier, in the shape of the other rule fields: an integer, off by
// default, 0 to 99, with a title and a description, in the section.
func TestCircuitBreakerSectionListsTheGuardrailBlockRatePerTier(t *testing.T) {
	section := circuitBreakerSection()
	fields, ok := section["fields"].([]map[string]any)
	if !ok {
		t.Fatalf("fields = %T", section["fields"])
	}
	byKey := map[string]map[string]any{}
	for _, f := range fields {
		byKey[f["key"].(string)] = f
	}
	for _, tier := range agentlifecycle.Tiers {
		key := breaker.TierKey(tier, platformconfig.KeyBreakerGuardrailBlockRatePercentSfx)
		f, ok := byKey[key]
		if !ok {
			t.Fatalf("no field %s", key)
		}
		reference := byKey[breaker.TierKey(tier, platformconfig.KeyBreakerErrorRatePercentSfx)]
		for _, attribute := range []string{"type", "title", "description", "section", "default", "minimum", "maximum"} {
			if _, ok := f[attribute]; !ok {
				t.Errorf("%s has no %s", key, attribute)
			}
			if _, ok := reference[attribute]; !ok {
				t.Errorf("the error rate field of %s has no %s: the shapes differ", tier, attribute)
			}
		}
		if f["type"] != "integer" || f["section"] != platformconfig.SectionCircuitBreaker || f["default"] != 0 ||
			f["minimum"] != 0 || f["maximum"] != breaker.MaxGuardrailBlockRatePercent {
			t.Errorf("%s = %+v", key, f)
		}
	}
	// A save of the new key is validated like the others.
	if reason := validateCircuitBreakerValues(platformconfig.SectionCircuitBreaker,
		map[string]any{"high_guardrail_block_rate_percent": float64(100)}); reason == "" {
		t.Fatal("100 % was accepted")
	}
}
