package response_test

// Both kinds of response (ADR-0058 E5.14a #2416, E5.14b #2676) from one
// firing of a rule that binds both: the same guards, bounds, expiry, early
// end, signals and audit events; one response of each kind per person; the
// throttle alone writes a governance entry.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
)

func TestBothKindsShareTheGuardsAndTheLifecycle(t *testing.T) {
	f := newFixture(t)
	user := f.user("both@example.com")
	operator := f.user("both-operator@example.com")
	f.bind(`{"throttle_user": {"duration_seconds": 1800}, "require_approval": {"duration_seconds": 3600}}`)

	// A client-origin firing starts neither.
	f.fire(user, securitysignal.OriginClient, securitysignal.OriginClient, securitysignal.OriginClient)
	if res := f.pass(); res.Started != 0 {
		t.Fatalf("client firing = %+v", res)
	}
	f.clock.Add(2 * time.Hour)

	// A server-origin firing starts both.
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	if res := f.pass(); res.Started != 2 {
		t.Fatalf("server firing = %+v, want both kinds", res)
	}
	byKind := map[string]response.View{}
	for _, v := range f.responses() {
		byKind[v.Kind] = v
	}
	throttle, approval := byKind[response.KindThrottleUser], byKind[response.KindRequireApproval]
	if !throttle.Active() || !approval.Active() || throttle.CauseSignalID != approval.CauseSignalID {
		t.Fatalf("responses = %+v", byKind)
	}
	if !throttle.ExpiresAt.Equal(throttle.StartedAt.Add(30*time.Minute)) || !approval.ExpiresAt.Equal(approval.StartedAt.Add(time.Hour)) {
		t.Fatalf("bounds: throttle %s..%s, approval %s..%s", throttle.StartedAt, throttle.ExpiresAt, approval.StartedAt, approval.ExpiresAt)
	}
	if f.governanceRows(user) != 1 {
		t.Fatal("want exactly the throttle's governance entry")
	}
	if f.restrictionSignals("throttled") != 1 || f.restrictionSignals("approval_required") != 1 ||
		f.restrictionAudits(response.AuditActionStarted) != 2 {
		t.Fatal("each start needs its signal and audit event")
	}

	// A second derived signal while both run starts nothing more (one
	// active response per kind and person).
	contributors := []string{
		f.denied(user, securitysignal.OriginServer, "/x"), f.denied(user, securitysignal.OriginServer, "/y"),
		f.denied(user, securitysignal.OriginServer, "/z"),
	}
	writeDerived(t, f, user, contributors)
	f.pass()
	if n := len(f.responses()); n != 2 {
		t.Fatalf("%d responses after a second firing, want 2", n)
	}
	if n := f.count(`SELECT count(*) FROM elitea_runtime.security_signal_response_evaluations WHERE outcome = 'already_active'`); n != 1 {
		t.Fatalf("%d already_active evaluations, want 1", n)
	}

	// The throttle expires; the escalation is ended early, once.
	f.clock.Set(throttle.ExpiresAt.Add(time.Second))
	if res := f.pass(); res.Ended != 1 {
		t.Fatalf("throttle expiry = %+v", res)
	}
	if _, err := f.engine.End(context.Background(), approval.ID, operator); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.End(context.Background(), approval.ID, operator); err == nil {
		t.Fatal("a second early end succeeded")
	}
	for _, v := range f.responses() {
		want := response.EndedByExpiry
		if v.Kind == response.KindRequireApproval {
			want = response.EndedByOperator
		}
		if v.Active() || v.EndedBy != want {
			t.Fatalf("%s ended %+v, want %s", v.Kind, v, want)
		}
	}
	if f.governanceRows(user) != 0 || f.restrictionSignals("observed") != 2 || f.restrictionAudits(response.AuditActionEnded) != 2 {
		t.Fatal("each end needs its signal and audit event, and the entry must be gone")
	}
	if n := f.count(`SELECT count(*) FROM elitea_runtime.security_signal_responses WHERE expires_at > started_at + interval '1 day'`); n != 0 {
		t.Fatal("a response outlives the platform maximum")
	}
}
