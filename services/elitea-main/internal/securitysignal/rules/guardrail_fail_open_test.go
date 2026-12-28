package rules_test

// derived.guardrail_fail_open (ADR-0058 decision 5, E5.13b #2674) as
// registered on Default, against PostgreSQL with the test clock (skipped
// without ELITEA_TEST_DATABASE_URL): one detector failing open in each of 5
// consecutive minutes fires once, 4 minutes do not, many failures in one
// minute are one member, two detectors are never added together, and a
// fail-closed failure is not counted. The signals are decoded from the
// gateway's wire form. No test sleeps.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// detectorFailure is a content.guardrail_unavailable of the detector type
// detectorType with disposition, as the gateway publishes it.
func detectorFailure(t *testing.T, c *clock, run, detectorType, disposition string) securitysignal.Input {
	t.Helper()
	s := gatewayBase(c, run, objectids.UserID{}, guardrailoutcome.SignalGuardrailUnavailable)
	s.Disposition = disposition
	s.Detector = map[string]string{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorFailure, "type": detectorType}
	return decodeGateway(t, s)
}

func TestOneDetectorFailingOpenInFiveConsecutiveMinutesFiresOnceAndFourDoNot(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	open := guardrailoutcome.DispositionErrorOpen
	for m := range 4 {
		// Three failures inside one minute are one member.
		for _, sec := range []int{5, 25, 45} {
			c.Set(contentEgressStart.Add(time.Duration(m)*time.Minute + time.Duration(sec)*time.Second))
			ingest(t, pool, r, detectorFailure(t, c, "run-fail", guardrailoutcome.DetectorTypeLlamaGuard, open))
		}
	}
	if got := derivedSignals(t, pool, securitysignal.TypeGuardrailFailOpen); len(got) != 0 {
		t.Fatalf("4 minutes fired %d", len(got))
	}
	c.Set(contentEgressStart.Add(4*time.Minute + 30*time.Second))
	ingest(t, pool, r, detectorFailure(t, c, "run-fail", guardrailoutcome.DetectorTypeLlamaGuard, open))
	got := derivedSignals(t, pool, securitysignal.TypeGuardrailFailOpen)
	if len(got) != 1 {
		t.Fatalf("%d derived signals after the fifth minute, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 5 || sig.Signal.Severity != securitysignal.SeverityHigh || !hasLabel(got[0], "group:detector") {
		t.Fatalf("count %d severity %s labels %v", sig.Signal.Count, sig.Signal.Severity, sig.Signal.Labels)
	}
	if sig.Actor.Type != "system" || sig.Actor.ID != securitysignal.DerivedActorID {
		t.Fatalf("the derived signal names an actor %+v: a detector is no person", sig.Actor)
	}
	// A sixth minute in the same window adds no second signal.
	c.Set(contentEgressStart.Add(5*time.Minute + 10*time.Second))
	ingest(t, pool, r, detectorFailure(t, c, "run-fail", guardrailoutcome.DetectorTypeLlamaGuard, open))
	if n := len(derivedSignals(t, pool, securitysignal.TypeGuardrailFailOpen)); n != 1 {
		t.Fatalf("%d derived signals after a sixth minute", n)
	}
}

func TestTwoDetectorsFailingOpenAreNotAddedTogether(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	open := guardrailoutcome.DispositionErrorOpen
	for m := range 5 {
		c.Set(contentEgressStart.Add(time.Duration(m)*time.Minute + 20*time.Second))
		// Alternate minutes: each detector fails in 2 or 3 of the 5.
		detectorType := guardrailoutcome.DetectorTypeLlamaGuard
		if m%2 == 1 {
			detectorType = guardrailoutcome.DetectorTypePresidio
		}
		ingest(t, pool, r, detectorFailure(t, c, "run-fail", detectorType, open))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeGuardrailFailOpen); len(got) != 0 {
		t.Fatalf("two detectors over 5 minutes fired %d", len(got))
	}
}

func TestAFailClosedDetectorIsNotAFailOpen(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(contentEgressStart)
	r := newReplica(t, rules.Default(), c, nil)
	for m := range 6 {
		c.Set(contentEgressStart.Add(time.Duration(m)*time.Minute + 20*time.Second))
		ingest(t, pool, r, detectorFailure(t, c, "run-fail", guardrailoutcome.DetectorTypeLlamaGuard, guardrailoutcome.DispositionErrorClosed))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeGuardrailFailOpen); len(got) != 0 {
		t.Fatalf("a fail-closed detector fired %d", len(got))
	}
}

// The groups and the member, with no database.
func TestGuardrailFailOpenGroupsByDetectorAndCountsMinutes(t *testing.T) {
	r := rules.GuardrailFailOpen()
	at := time.Date(2026, 12, 9, 9, 4, 59, 0, time.UTC)
	e := securitysignal.Entry{
		Time: at, Actor: securitysignal.Actor{Type: "user", ID: "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47", Role: "subject"},
		Signal: securitysignal.Signal{
			Type: securitysignal.TypeGuardrailUnavailable, Category: "content", Origin: securitysignal.OriginServer,
			Disposition: securitysignal.DispositionErrorOpen, Confidence: securitysignal.ConfidenceHigh,
			Detector: &securitysignal.SignalDetector{Component: guardrailoutcome.SignalComponent, Name: guardrailoutcome.DetectorFailure, Type: guardrailoutcome.DetectorTypeLlamaGuard},
		},
	}
	gs := r.Groups(e)
	if len(gs) != 1 || gs[0].Key.Kinds() != "detector" {
		t.Fatalf("groups %+v, want the detector (never the person of the request)", gs)
	}
	m, ok := r.Member(e)
	later := e
	later.Time = at.Add(-50 * time.Second)
	m2, _ := r.Member(later)
	if !ok || m != "2026-12-09T09:04Z" || m != m2 {
		t.Fatalf("members %q and %q, want one minute bucket", m, m2)
	}
	closed := e
	closed.Signal.Disposition = securitysignal.DispositionErrorClosed
	if gs := r.Groups(closed); len(gs) != 0 {
		t.Fatalf("a fail-closed failure gave groups %+v", gs)
	}
	noDetector := e
	noDetector.Signal.Detector = nil
	if gs := r.Groups(noDetector); len(gs) != 0 {
		t.Fatalf("a failure with no detector gave groups %+v", gs)
	}
}
