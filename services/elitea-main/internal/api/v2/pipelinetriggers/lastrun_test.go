package pipelinetriggers

import "testing"

func TestLastRunStatusOfEveryAnswerState(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name   string
		answer lastRunAnswer
		want   string
	}{
		{"streaming", lastRunAnswer{streaming: true}, lastRunRunning},
		{"streaming wins over a cancel request", lastRunAnswer{streaming: true, cancelled: true}, lastRunRunning},
		{"not settled yet", lastRunAnswer{}, lastRunRunning},
		{"typed failure", lastRunAnswer{isError: &yes, errorCode: "approval_required_unattended"}, lastRunFailed},
		{"untyped failure", lastRunAnswer{isError: &yes}, lastRunFailed},
		{"a code without is_error", lastRunAnswer{errorCode: "cap_reached"}, lastRunFailed},
		{"finished", lastRunAnswer{isError: &no}, lastRunSucceeded},
		{"stopped", lastRunAnswer{isError: &no, cancelled: true}, lastRunStopped},
		{"parked at an approval step", lastRunAnswer{parked: true}, lastRunAwaitingApproval},
		{"parked with the stream still open", lastRunAnswer{parked: true, streaming: true}, lastRunAwaitingApproval},
		{"a parked run a person stopped", lastRunAnswer{parked: true, isError: &no, cancelled: true}, lastRunStopped},
		{"an untyped failure that kept a pause card", lastRunAnswer{parked: true, isError: &yes}, lastRunFailed},
		{"a failure that was also cancelled stays a failure", lastRunAnswer{isError: &yes, cancelled: true}, lastRunFailed},
	}
	for _, tc := range cases {
		if got := lastRunStatusOf(tc.answer); got != tc.want {
			t.Errorf("%s: lastRunStatusOf = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLastRunOwnFire(t *testing.T) {
	for result, want := range map[string]bool{resultDispatched: true, resultFailed: false, resultSkippedOverlap: false} {
		value := result
		if got := lastRunOwnFire(&value); got != want {
			t.Errorf("lastRunOwnFire(%q) = %v, want %v", result, got, want)
		}
	}
	if !lastRunOwnFire(nil) {
		t.Error("a schedule that never fired has no other fire to defer to")
	}
}
