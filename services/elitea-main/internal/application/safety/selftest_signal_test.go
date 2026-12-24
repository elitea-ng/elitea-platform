package safety

// The self-test source and the self-test failures (ADR-0058 E3.7c): only the
// self-test writes source self_test, and only on the synthetic agent; every
// way a pass fails is named, so it raises a high signal.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"
	"time"
)

// A suspension through Create is manual: the request has no exported source,
// and the self-test source is refused for any target but the synthetic
// agent or for a person.
func TestOnlyTheSelfTestWritesTheSelfTestSource(t *testing.T) {
	t.Parallel()
	store, _, service, _ := newFixture(t)
	created, err := service.Create(context.Background(), platformAdmin, CreateRequest{
		Target: Target{Scope: ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(3)}, Reason: "incident",
	})
	if err != nil || created.Source != SourceManual {
		t.Fatalf("a route suspension = %+v, %v; want source manual", created, err)
	}
	for name, c := range map[string]struct {
		actor  Actor
		target Target
	}{
		"a real agent":              {selfTestActor, Target{Scope: ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(3), ApplicationID: objectids.ApplicationIDFromTestNumber(9)}},
		"a project":                 {selfTestActor, Target{Scope: ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(3)}},
		"the platform":              {selfTestActor, Target{Scope: ScopePlatform}},
		"a person on the synthetic": {platformAdmin, selfTestTarget},
	} {
		if _, err := service.Create(context.Background(), c.actor, CreateRequest{
			Target: c.target, Reason: "x", Confirmation: PlatformStopConfirmation, source: SourceSelfTest,
		}); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("%s: self-test source = %v, want ErrInvalidTarget", name, err)
		}
	}
	for _, row := range store.rows {
		if row.Source == SourceSelfTest {
			t.Fatalf("a self-test row was written outside the self-test: %+v", row)
		}
	}
}

func TestSelfTestFailuresAreAClosedSet(t *testing.T) {
	t.Parallel()
	for _, code := range []string{SelfTestFailureSuspend, SelfTestFailureNotRefused, SelfTestFailureSLO,
		SelfTestFailureResume, SelfTestFailureStillRefused, SelfTestFailureLeftActive, SelfTestFailureStaleRow} {
		if !ValidSelfTestFailure(code) {
			t.Errorf("%s is not valid", code)
		}
	}
	if ValidSelfTestFailure("") || ValidSelfTestFailure("other") {
		t.Fatal("an unknown failure is valid")
	}
	r := SelfTestResult{Failure: SelfTestFailureSLO, LeftActive: true, StaleRow: true}
	if got := r.Failures(); !slices.Equal(got, []string{SelfTestFailureSLO, SelfTestFailureLeftActive, SelfTestFailureStaleRow}) {
		t.Fatalf("failures = %v", got)
	}
	if got := (SelfTestResult{}).Failures(); len(got) != 0 {
		t.Fatalf("a clean pass has failures %v", got)
	}
}

// A pass whose admission check is over the SLO names it; a synthetic row
// an earlier pass left active is reported as stale.
func TestSelfTestNamesItsFailureAndAStaleRow(t *testing.T) {
	t.Parallel()
	_, gate, service, _ := newFixture(t)
	var recorded []SelfTestResult
	calls := 0
	selfTest, err := NewSelfTest(service, gate, SelfTestOptions{
		SLO: time.Nanosecond,
		Now: func() time.Time {
			calls++
			return time.Unix(1_800_000_000, 0).Add(time.Duration(calls) * time.Second)
		},
		Record: func(_ context.Context, r SelfTestResult) { recorded = append(recorded, r) },
	})
	if err != nil {
		t.Fatal(err)
	}
	// A crashed pass left the synthetic suspension active.
	if _, err := service.Create(context.Background(), selfTestActor, CreateRequest{
		Target: selfTestTarget, Reason: SelfTestReason, source: SourceSelfTest,
	}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := selfTest.Pass(context.Background()); outcome != "error" || err == nil {
		t.Fatalf("outcome = %s, %v", outcome, err)
	}
	if len(recorded) != 1 || recorded[0].Failure != SelfTestFailureSLO || !recorded[0].StaleRow || recorded[0].LeftActive {
		t.Fatalf("recorded = %+v", recorded)
	}
}
