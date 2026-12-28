package rules_test

// derived.secret_exposure on a baseline-only install (ADR-0058 E5.13b
// #2674, E1.12 #2353): the built-in secrets detector is the only one, and
// the rules run with their code defaults. A provider key with a valid
// checksum that a model wrote into its answer is a secrets verdict labelled
// confidence:high; the shared mapping (guardrailoutcome.MapVerdict, the one
// the gateway and the reconcile routine use) gives content.secret from the
// validated class, high. The gateway's signal is the fixture: three answers
// of three runs of one agent fire the rule once; the same three answers as a
// bare pattern (confidence:low) fire nothing. Skipped without
// ELITEA_TEST_DATABASE_URL. No test sleeps.

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// plantedKeyVerdict is the gateway's signal of a secrets verdict on the
// output of run of agent, with the verdict's labels.
func plantedKeyVerdict(t *testing.T, c *clock, run string, labels []string) securitysignal.Input {
	t.Helper()
	m, ok := guardrailoutcome.MapVerdict(guardrailoutcome.DetectorTypeSecrets, labels, guardrailoutcome.Masked)
	if !ok || m.Type != guardrailoutcome.SignalSecret {
		t.Fatalf("a secrets verdict mapped to %+v %v", m, ok)
	}
	s := gatewaySignal{
		V: 1, EventID: uuid.NewString(), Type: m.Type, Disposition: m.Disposition,
		Confidence: guardrailoutcome.ConfidenceFromLabels(labels),
		Detector:   map[string]string{"component": guardrailoutcome.SignalComponent, "name": m.Detector, "type": guardrailoutcome.DetectorTypeSecrets},
		Labels:     labels, ProjectID: objectids.ProjectIDFromTestNumber(7), ExecutionID: run, ApplicationID: secretAgent, Stage: "output",
		Time: c.Now(), Origin: guardrailoutcome.OriginServer,
	}
	return decodeGateway(t, s)
}

func TestAPlantedValidKeyInThreeAnswersOfOneAgentFiresOnABaselineOnlyInstall(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	validated := []string{"confidence:high", "github-token"}
	for n := 1; n <= 3; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n*5) * time.Minute))
		ingest(t, pool, r, plantedKeyVerdict(t, c, fmt.Sprintf("leak-run-%d", n), validated))
	}
	got := derivedSignals(t, pool, securitysignal.TypeSecretExposure)
	if len(got) != 1 {
		t.Fatalf("%d derived.secret_exposure, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 3 || sig.Target == nil || sig.Target.ID != fmt.Sprint(secretAgent) ||
		sig.Signal.Severity != securitysignal.SeverityHigh || got[0].ProjectID != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("derived %+v in project %s", sig, got[0].ProjectID)
	}
	// The raw signals stayed high confidence: the validated class.
	var raw int
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE signal_type = 'content.secret'
   AND convert_from(canonical, 'UTF8')::jsonb #>> '{signal,confidence}' = 'high'`).Scan(&raw); err != nil || raw == 0 {
		t.Fatalf("%d high content.secret rows (%v)", raw, err)
	}
}

func TestABarePatternInThreeAnswersFiresNothingOnABaselineOnlyInstall(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	pattern := []string{"confidence:low", "password-assignment"}
	for n := 1; n <= 3; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n*5) * time.Minute))
		ingest(t, pool, r, plantedKeyVerdict(t, c, fmt.Sprintf("pattern-run-%d", n), pattern))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeSecretExposure); len(got) != 0 {
		t.Fatalf("%d derived.secret_exposure from bare patterns", len(got))
	}
}
