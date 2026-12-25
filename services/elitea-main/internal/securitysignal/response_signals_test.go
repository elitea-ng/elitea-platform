package securitysignal

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"
	"time"
)

// E5.14a/E5.14b: each start and end of a response is one
// resource.user_restricted signal with the person as subject, a fixed event
// id per response and phase, labels from closed sets, and the cause as the
// related event.
func TestDeriveUserRestrictedSignal(t *testing.T) {
	t.Parallel()
	cause := "6f1e0a2b-3c4d-4e5f-8a9b-0c1d2e3f4a5b"
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	start := UserRestriction{ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](41), Phase: RestrictionStarted, Kind: RestrictionThrottleUser, Cause: "rule",
		UserID: objectids.UserIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7), CauseEventID: cause, At: at}
	in, ok := DeriveUserRestrictedSignal(start)
	if !ok || in.Type != TypeUserRestricted || in.Disposition != DispositionThrottled || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) ||
		in.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(9), Role: "subject"}) || !in.Time.Equal(at) {
		t.Fatalf("start = %+v", in)
	}
	for _, l := range []string{"kind:throttle_user", "cause:rule", "response:" + objectids.V4FromTestNumber[objectids.ObjectID](41).String(), "phase:started", "related_event:" + cause} {
		if !slices.Contains(in.Labels, l) {
			t.Errorf("start labels %v lack %q", in.Labels, l)
		}
	}
	if err := checkInputShape(in); err != nil {
		t.Fatalf("start shape: %v", err)
	}
	again, _ := DeriveUserRestrictedSignal(start)
	if again.EventID != in.EventID {
		t.Fatal("a retried start has a new event id")
	}
	approval := start
	approval.Kind = RestrictionRequireApproval
	if a, ok := DeriveUserRestrictedSignal(approval); !ok || a.Disposition != DispositionApprovalRequired {
		t.Fatalf("approval start = %+v", a)
	}
	end := start
	end.Phase, end.EndedBy = RestrictionEnded, "expiry"
	out, ok := DeriveUserRestrictedSignal(end)
	if !ok || out.Disposition != DispositionObserved || out.EventID == in.EventID || !slices.Contains(out.Labels, "ended_by:expiry") {
		t.Fatalf("end = %+v", out)
	}
	sev, err := Builtin().DefaultSeverity(TypeUserRestricted, out.Disposition, "")
	if err != nil || sev != SeverityInfo {
		t.Fatalf("end severity = %s, %v", sev, err)
	}
	for name, c := range map[string]UserRestriction{
		"no response":      {Phase: RestrictionStarted, Kind: RestrictionThrottleUser, Cause: "rule", UserID: objectids.UserIDFromTestNumber(9)},
		"no person":        {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionStarted, Kind: RestrictionThrottleUser, Cause: "rule"},
		"free cause":       {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionStarted, Kind: RestrictionThrottleUser, Cause: "because", UserID: objectids.UserIDFromTestNumber(9)},
		"free end":         {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionEnded, Kind: RestrictionThrottleUser, Cause: "rule", EndedBy: "x", UserID: objectids.UserIDFromTestNumber(9)},
		"erasure end":      {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionEnded, Kind: RestrictionThrottleUser, Cause: "rule", EndedBy: "erasure", UserID: objectids.UserIDFromTestNumber(9)},
		"unknown kind":     {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionStarted, Kind: "block", Cause: "rule", UserID: objectids.UserIDFromTestNumber(9)},
		"unknown phase":    {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: "paused", Kind: RestrictionThrottleUser, Cause: "rule", UserID: objectids.UserIDFromTestNumber(9)},
		"unknown end kind": {ResponseID: objectids.V4FromTestNumber[objectids.ObjectID](1), Phase: RestrictionEnded, Kind: "block", Cause: "rule", EndedBy: "expiry", UserID: objectids.UserIDFromTestNumber(9)},
	} {
		if _, ok := DeriveUserRestrictedSignal(c); ok {
			t.Errorf("%s derived a signal", name)
		}
	}
	noCause := start
	noCause.CauseEventID = "not a uuid"
	if n, _ := DeriveUserRestrictedSignal(noCause); slices.ContainsFunc(n.Labels, func(l string) bool { return l == "related_event:not a uuid" }) {
		t.Fatal("a cause that is not an event id became a label")
	}
}
