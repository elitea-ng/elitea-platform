package securitysignal

import "github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"

// gatewayRefusalDetectors declares the detectors of the LLM gateway's
// refusal signals (ADR-0058 section 3, stories E1.5, issue 2346, and E1.13,
// issue 2354, taxonomy 1.6.0), from the one data table both modules use
// (libs/go/guardrailoutcome.RefusalDetectors):
//   - gateway-admission/rate_limit and gateway-admission/budget for
//     resource.rate_limited and resource.budget_exceeded, high: a
//     deterministic refusal;
//   - gateway-provider-filter/<dialect> for content.provider_refusal,
//     medium: the provider ran its own classifier, and ADR-0058 decision 1
//     says "A classifier verdict is medium".
func gatewayRefusalDetectors() []Detector {
	ds := guardrailoutcome.RefusalDetectors()
	out := make([]Detector, 0, len(ds))
	for _, d := range ds {
		out = append(out, Detector{Component: d.Component, Name: d.Name, Confidence: Confidence(d.Confidence)})
	}
	return out
}
