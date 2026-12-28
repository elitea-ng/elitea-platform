package rules_test

// The three rules of E5.13b (#2674) honour E5.13a's overrides (#2415): each
// is registered on Default with the issue's defaults, and a rule switched
// off through an override counts and writes nothing, while the same signal
// with the rule on reaches its counter. No database: the transaction
// records the statements the evaluator sends.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// contentEgressEntries is one signal each of the three rules counts.
func contentEgressEntries() map[string]securitysignal.Entry {
	at := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	return map[string]securitysignal.Entry{
		securitysignal.TypeEgressProbe: {
			EventID: "00000000-0000-4000-8000-000000000011", Time: at, ProjectID: objectids.ProjectIDFromTestNumber(7),
			Actor:       securitysignal.Actor{Type: "unknown"},
			Correlation: &securitysignal.Correlation{CorrelationID: "run-1"},
			Signal: securitysignal.Signal{
				Type: securitysignal.TypeEgressHostRefused, Category: "egress", Origin: securitysignal.OriginServer,
				Disposition: securitysignal.DispositionBlocked,
				Provenance:  &securitysignal.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "evil.example:443"},
			},
		},
		securitysignal.TypeGuardrailFailOpen: {
			EventID: "00000000-0000-4000-8000-000000000012", Time: at, ProjectID: objectids.ProjectIDFromTestNumber(7),
			Actor: securitysignal.Actor{Type: "unknown"},
			Signal: securitysignal.Signal{
				Type: securitysignal.TypeGuardrailUnavailable, Category: "content", Origin: securitysignal.OriginServer,
				Disposition: securitysignal.DispositionErrorOpen, Confidence: securitysignal.ConfidenceHigh,
				Detector: &securitysignal.SignalDetector{Component: guardrailoutcome.SignalComponent, Name: guardrailoutcome.DetectorFailure, Type: guardrailoutcome.DetectorTypeLlamaGuard},
			},
		},
		securitysignal.TypeSecretExposure: {
			EventID: "00000000-0000-4000-8000-000000000013", Time: at, ProjectID: objectids.ProjectIDFromTestNumber(7),
			Actor:       securitysignal.Actor{Type: "unknown"},
			Target:      &securitysignal.Target{Type: "application", ID: "41"},
			Correlation: &securitysignal.Correlation{CorrelationID: "run-1"},
			Signal: securitysignal.Signal{
				Type: securitysignal.TypeContentSecret, Category: "content", Origin: securitysignal.OriginServer,
				Disposition: securitysignal.DispositionMasked, Confidence: securitysignal.ConfidenceHigh,
				Labels:   []string{"stage:output"},
				Detector: &securitysignal.SignalDetector{Component: guardrailoutcome.SignalComponent, Name: guardrailoutcome.DetectorSecretValidated, Type: guardrailoutcome.DetectorTypeSecrets},
			},
		},
	}
}

func TestTheContentAndEgressRulesAreRegisteredWithTheIssueDefaults(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	medium := securitysignal.ConfidenceMedium
	want := map[string]rules.Settings{
		securitysignal.TypeEgressProbe:       {Threshold: 10, Window: time.Hour, MinConfidence: medium, Enabled: true},
		securitysignal.TypeGuardrailFailOpen: {Threshold: 5, Window: 5 * time.Minute, MinConfidence: medium, Enabled: true},
		securitysignal.TypeSecretExposure:    {Threshold: 3, Window: time.Hour, MinConfidence: medium, Enabled: true},
	}
	seen := 0
	for _, l := range ev.Rules() {
		w, ok := want[l.ID]
		if !ok {
			continue
		}
		seen++
		if l.Default != w || l.Effective != w || l.NotifyOnly {
			t.Errorf("%s: listing %+v, want default and effective %+v, not notify-only", l.ID, l, w)
		}
	}
	if seen != len(want) {
		t.Fatalf("the rules listing shows %d of the %d rules", seen, len(want))
	}
}

func TestEachContentAndEgressRuleSwitchedOffByAnOverrideWritesNothing(t *testing.T) {
	off := false
	for id, e := range contentEgressEntries() {
		on, err := rules.New(rules.Config{})
		if err != nil {
			t.Fatal(err)
		}
		tx := &recordingTx{}
		_ = on.ObserveSignal(context.Background(), tx, e, nil)
		if len(tx.statements) == 0 {
			t.Fatalf("%s: the signal reached no counter with the rule on; the test proves nothing", id)
		}
		disabled, err := rules.New(rules.Config{Overrides: overrides{id: {Enabled: &off}}})
		if err != nil {
			t.Fatal(err)
		}
		tx = &recordingTx{}
		if err := disabled.ObserveSignal(context.Background(), tx, e, nil); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(tx.statements) != 0 {
			t.Fatalf("%s switched off still wrote %v", id, tx.statements)
		}
		// Switched off, it is still registered and listed.
		if _, ok := disabled.Rule(id); !ok {
			t.Fatalf("%s is no longer listed once switched off", id)
		}
	}
}
