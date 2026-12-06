package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The posture sources are the installed evaluator and keys and the stream
// window: the posture shows the evaluator's client_keyed_rules_off (E2.8)
// and a missing key (E0.14), and never reads a nil pool.
func TestSecuritySignalPostureSourcesWireTheEvaluatorAndKeys(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ks := keys.Load(keys.Config{Lookup: func(string) (string, bool) { return "", false }, QuietMissing: true})
	src := securitySignalPostureSources(&securitySignals{rules: ev, keys: ks}, nil, func(name string) (string, bool) {
		if name == securitySignalStreamMaxAgeEnv {
			return "72h", true
		}
		return "", false
	})
	if src.DB != nil || src.ReconcileWindow != 72*time.Hour {
		t.Fatalf("sources %+v", src)
	}
	entries, err := posture.Read(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, e := range entries {
		reasons = append(reasons, e.Reason)
	}
	if !slices.Contains(reasons, rules.PostureClientKeyedRulesOff) || !slices.Contains(reasons, posture.ReasonKeyMissing) {
		t.Fatalf("posture reasons %q, want the evaluator's entry and a missing key", reasons)
	}
}
