package rules_test

// derived.secret_exposure (ADR-0058 decision 5, E5.13b #2674) as registered
// on Default, against PostgreSQL with the test clock (skipped without
// ELITEA_TEST_DATABASE_URL): a credential in the output of 3 distinct runs
// of one agent in an hour fires once, 2 runs do not, the same run counted
// many times is one member, an input-stage finding and another agent's runs
// are not added in. The signals are decoded from the gateway's wire form.
// No test sleeps.

import (
	"fmt"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// secretAgent is the agent (application) of the secret tests.
var secretAgent = objectids.ApplicationIDFromTestNumber(41)

// secretFinding is a content.secret of the gateway's secrets detector in
// run of agent, on stage, as the gateway publishes it. class is the
// detector class: DetectorSecretValidated (a vendor prefix with a valid
// checksum, high) or DetectorSecretPattern (an unvalidated pattern, low).
func secretFinding(t *testing.T, c *clock, run string, agent objectids.ApplicationID, stage, class string) securitysignal.Input {
	t.Helper()
	s := gatewayBase(c, run, objectids.UserID{}, guardrailoutcome.SignalSecret)
	s.Disposition = guardrailoutcome.DispositionMasked
	s.Detector = map[string]string{"component": guardrailoutcome.SignalComponent, "name": class, "type": guardrailoutcome.DetectorTypeSecrets}
	s.Stage = stage
	s.ApplicationID = agent
	return decodeGateway(t, s)
}

func TestASecretInTheOutputOfThreeRunsOfOneAgentFiresOnceAndTwoDoNot(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	validated := guardrailoutcome.DetectorSecretValidated
	for n := 1; n <= 2; n++ {
		// Each run leaks the key in three answers: one member per run.
		for step := range 3 {
			c.Set(contentEgressStart.Add(time.Duration(n*10+step) * time.Minute))
			ingest(t, pool, r, secretFinding(t, c, fmt.Sprintf("run-%d", n), secretAgent, "output", validated))
		}
	}
	if got := derivedSignals(t, pool, securitysignal.TypeSecretExposure); len(got) != 0 {
		t.Fatalf("2 runs fired %d", len(got))
	}
	c.Set(contentEgressStart.Add(40 * time.Minute))
	ingest(t, pool, r, secretFinding(t, c, "run-3", secretAgent, "output", validated))
	got := derivedSignals(t, pool, securitysignal.TypeSecretExposure)
	if len(got) != 1 {
		t.Fatalf("%d derived signals after the third run, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 3 || sig.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("count %d severity %s, want 3 runs at high", sig.Signal.Count, sig.Signal.Severity)
	}
	if sig.Target == nil || sig.Target.Type != "application" || sig.Target.ID != fmt.Sprint(secretAgent) {
		t.Fatalf("target %+v, want the agent", sig.Target)
	}
	if sig.Actor.Type != "system" || len(sig.Signal.Folded) != 3 {
		t.Fatalf("actor %+v folded %v", sig.Actor, sig.Signal.Folded)
	}
}

func TestInputSecretsAndAnotherAgentsRunsAreNotCounted(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	validated := guardrailoutcome.DetectorSecretValidated
	for n := 1; n <= 4; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n) * time.Minute))
		// A key the person typed (input) is not an exposure by the agent.
		ingest(t, pool, r, secretFinding(t, c, fmt.Sprintf("in-%d", n), secretAgent, "input", validated))
	}
	for n := 1; n <= 2; n++ {
		c.Set(contentEgressStart.Add(time.Duration(10+n) * time.Minute))
		ingest(t, pool, r, secretFinding(t, c, fmt.Sprintf("a-%d", n), secretAgent, "output", validated))
		ingest(t, pool, r, secretFinding(t, c, fmt.Sprintf("b-%d", n), objectids.ApplicationIDFromTestNumber(42), "output", validated))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeSecretExposure); len(got) != 0 {
		t.Fatalf("input findings and two agents of 2 runs each fired %d", len(got))
	}
}

func TestAnUnvalidatedSecretPatternIsUnderTheDefaultFloor(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	for n := 1; n <= 4; n++ {
		c.Set(contentEgressStart.Add(time.Duration(n) * time.Minute))
		ingest(t, pool, r, secretFinding(t, c, fmt.Sprintf("run-%d", n), secretAgent, "output", guardrailoutcome.DetectorSecretPattern))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeSecretExposure); len(got) != 0 {
		t.Fatalf("low-confidence patterns fired %d", len(got))
	}
}

// The groups and the member, with no database.
func TestSecretExposureGroupsByAgentOnTheOutputStage(t *testing.T) {
	r := rules.SecretExposure()
	e := securitysignal.Entry{
		ProjectID:   objectids.ProjectIDFromTestNumber(7),
		Actor:       securitysignal.Actor{Type: "user", ID: "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47", Role: "subject"},
		Target:      &securitysignal.Target{Type: "application", ID: "41"},
		Correlation: &securitysignal.Correlation{CorrelationID: "run-1"},
		Signal: securitysignal.Signal{
			Type: securitysignal.TypeContentSecret, Category: "content", Origin: securitysignal.OriginServer,
			Confidence: securitysignal.ConfidenceHigh, Labels: []string{"stage:output", "route:/v1/chat/completions"},
		},
	}
	if gs := r.Groups(e); len(gs) != 1 || gs[0].Key.Kinds() != "target" {
		t.Fatalf("groups %+v, want the agent (never the person)", gs)
	}
	if m, ok := r.Member(e); !ok || m != "run-1" {
		t.Fatalf("member %q %v, want the run", m, ok)
	}
	input := e
	input.Signal.Labels = []string{"stage:input"}
	if gs := r.Groups(input); len(gs) != 0 {
		t.Fatalf("an input finding gave groups %+v", gs)
	}
	person := e
	person.Target = &securitysignal.Target{Type: "user", ID: "6e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47"}
	if gs := r.Groups(person); len(gs) != 0 {
		t.Fatalf("a person target gave groups %+v", gs)
	}
}
