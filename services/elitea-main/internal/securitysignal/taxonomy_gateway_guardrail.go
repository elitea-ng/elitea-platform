package securitysignal

import "github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"

// gatewayGuardrailDetectors declares the detector classes of the LLM
// gateway's guardrail verdict signals (ADR-0058 section 3, story E1.4b,
// issue 2646, taxonomy 1.5.0): component gateway-guardrail, one name per
// class, the confidence from the one data table both modules use
// (libs/go/guardrailoutcome.DetectorClasses). A signal names a class, not
// the governance entry or the detector an administrator named: those are
// typed text that no registry can declare in advance, and the verdict row
// with the same event id holds them.
func gatewayGuardrailDetectors() []Detector {
	classes := guardrailoutcome.DetectorClasses()
	out := make([]Detector, 0, len(classes))
	for _, c := range classes {
		out = append(out, Detector{Component: guardrailoutcome.SignalComponent, Name: c.Name, Confidence: Confidence(c.Confidence)})
	}
	return out
}
