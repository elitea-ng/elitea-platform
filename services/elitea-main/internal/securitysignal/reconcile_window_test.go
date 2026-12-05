package securitysignal

import (
	"slices"
	"testing"
	"time"
)

func TestWindowPosture(t *testing.T) {
	days := func(n int) *int { return &n }
	reasons := func(es []WindowPostureEntry) []string {
		out := []string{}
		for _, e := range es {
			out = append(out, e.Reason)
		}
		return out
	}
	for name, c := range map[string]struct {
		window    time.Duration
		retention *int
		want      []string
	}{
		"default window, longer retention": {DefaultGatewaySignalMaxAge, days(92), []string{}},
		"default window, keep forever":     {DefaultGatewaySignalMaxAge, nil, []string{}},
		"3-day window, 3-day retention":    {72 * time.Hour, days(3), []string{PostureReconcileWindowShortened}},
		"default window, 3-day retention":  {DefaultGatewaySignalMaxAge, days(3), []string{PostureReconcileWindowExceedsRetention}},
		"3-day window, 2-day retention": {72 * time.Hour, days(2),
			[]string{PostureReconcileWindowShortened, PostureReconcileWindowExceedsRetention}},
	} {
		if got := reasons(windowPosture(c.window, c.retention)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	got := windowPosture(72*time.Hour, days(3))[0].Message
	if got != "reconcile window shortened to 3 days by the retention setting" {
		t.Fatalf("message %q", got)
	}
}

func TestReconcileWindowSignalIsOnePerWindowValue(t *testing.T) {
	first, again := ReconcileWindowEventID(72*time.Hour), ReconcileWindowEventID(3*24*time.Hour)
	if first != again {
		t.Fatal("the event id of one window differs between calls")
	}
	if ReconcileWindowEventID(72*time.Hour) == ReconcileWindowEventID(48*time.Hour) {
		t.Fatal("two windows share an event id")
	}
	in := reconcileWindowInput(72*time.Hour, time.Now())
	if in.Type != TypeControlDisabled || in.AttributeValue != ChangeReconcileWindowShortened ||
		!slices.Contains(in.Labels, LabelChange+ChangeReconcileWindowShortened) || !slices.Contains(in.Labels, LabelWindow+"72h") {
		t.Fatalf("input %+v", in)
	}
	typ, ok := Builtin().Lookup(TypeControlDisabled)
	if !ok {
		t.Fatal("platform.control_disabled is not registered")
	}
	if sev, err := typ.DefaultSeverity(DispositionObserved, ChangeReconcileWindowShortened); err != nil || sev != SeverityHigh {
		t.Fatalf("severity %s, %v; want high", sev, err)
	}
	if in.Actor.Type != "system" || in.Actor.ID != SignalProducerID {
		t.Fatalf("actor %+v", in.Actor)
	}
}

func TestWindowLabelKeepsDistinctWindowsApart(t *testing.T) {
	for window, want := range map[time.Duration]string{
		72 * time.Hour: "72h", 90 * time.Minute: "1h30m0s", 100 * time.Minute: "1h40m0s", 30 * time.Minute: "30m0s",
	} {
		if got := windowLabel(window); got != want {
			t.Errorf("windowLabel(%s) = %q, want %q", window, got, want)
		}
	}
	in := reconcileWindowInput(90*time.Minute, time.Now())
	if !slices.Contains(in.Labels, LabelWindow+"1h30m0s") {
		t.Fatalf("labels %v", in.Labels)
	}
}
