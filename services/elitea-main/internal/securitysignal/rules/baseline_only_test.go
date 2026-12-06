package rules_test

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// On a baseline-only install (ADR-0058 E1.12, issue 2353) the only
// prompt-attack detector is the heuristic one, low confidence: an injection
// in a tool result is a signal of low confidence, and no counter of the
// registered rules moves, for every person role the signal can name.
func TestBaselineInjectionInAToolResultMovesNoRuleCounter(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	confidence, ok := guardrailoutcome.DetectorConfidence(guardrailoutcome.DetectorInjectionHeuristic)
	if !ok || securitysignal.Confidence(confidence) != securitysignal.ConfidenceLow {
		t.Fatalf("the heuristic detector is declared %q, want low", confidence)
	}
	for _, role := range []string{"subject", "affected"} {
		e := entry(role)
		e.Signal.Confidence = securitysignal.Confidence(confidence)
		e.Signal.Detector = &securitysignal.SignalDetector{Component: guardrailoutcome.SignalComponent, Name: guardrailoutcome.DetectorInjectionHeuristic}
		e.Signal.Provenance = &securitysignal.SignalProvenance{Kind: "tool_result", Author: "a1b2", Digest: "d1"}
		tx := &recordingTx{}
		if err := ev.ObserveSignal(context.Background(), tx, e, nil); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if len(tx.statements) != 0 {
			t.Fatalf("%s: a low-confidence baseline injection reached the rule counters: %v", role, tx.statements)
		}
		// The control: the same signal from a classifier (medium) counts.
		e.Signal.Confidence = securitysignal.ConfidenceMedium
		tx = &recordingTx{}
		_ = ev.ObserveSignal(context.Background(), tx, e, nil)
		if len(tx.statements) == 0 {
			t.Fatalf("%s: a medium-confidence injection reached no counter; the test proves nothing", role)
		}
	}
}
