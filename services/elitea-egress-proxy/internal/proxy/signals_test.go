package proxy

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// fakeClock is the signal aggregation's clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// capturedSignals stands in for the audit reporter: the sink of the
// aggregation.
type capturedSignals struct {
	mu      sync.Mutex
	signals []Signal
}

func (c *capturedSignals) submit(s []Signal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signals = append(c.signals, s...)
}

func (c *capturedSignals) all() []Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Signal(nil), c.signals...)
}

func newSignalHarness(t *testing.T, opts ...harnessOption) (*harness, *Signals, *fakeClock, *capturedSignals) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	signals := NewSignals(time.Minute, clock.Now)
	captured := &capturedSignals{}
	signals.SetSink(captured.submit)
	h := newHarness(t, append([]harnessOption{func(o *Options) { o.Signals = signals }}, opts...)...)
	return h, signals, clock, captured
}

func onlySignal(t *testing.T, got []Signal) Signal {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("want one signal, got %d: %+v", len(got), got)
	}
	if got[0].EventID == "" {
		t.Fatal("a signal has no event id")
	}
	return got[0]
}

func TestARefusedHostGivesASignalWithTheRunProjectAndHost(t *testing.T) {
	h, signals, _, captured := newSignalHarness(t)
	h.expectRefused("evil.example:443", basic(h.token("exec-host", []string{"example.com"}, time.Hour)), 403, ReasonHostNotAllowed)
	signals.Flush(true)
	got := onlySignal(t, captured.all())
	if got.Type != refusalsignal.HostRefused || got.Reason != ReasonHostNotAllowed || got.ExecutionID != "exec-host" ||
		got.ProjectID != objectids.ProjectIDFromTestNumber(9) || got.Host != "evil.example" || got.Port != 443 || got.ClientKey != "" || got.Count != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestOneThousandRefusalsInOneWindowAreOneSignal(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	signals := NewSignals(time.Minute, clock.Now)
	captured := &capturedSignals{}
	signals.SetSink(captured.submit)
	for n := range 1000 {
		signals.record(refusal{reason: ReasonHostNotAllowed, executionID: "exec-flood", projectID: objectids.ProjectIDFromTestNumber(9),
			host: fmt.Sprintf("h%d.example", n), port: 443, peer: "10.0.0.5:5000"})
		if n == 500 {
			clock.advance(30 * time.Second)
		}
	}
	signals.Flush(false)
	if got := captured.all(); len(got) != 0 {
		t.Fatalf("a window open for 30 seconds was sent: %+v", got)
	}
	clock.advance(30 * time.Second)
	signals.Flush(false)
	got := onlySignal(t, captured.all())
	if got.Count != 1000 || got.Host != "h0.example" || got.LastSeen.Sub(got.FirstSeen) != 30*time.Second {
		t.Fatalf("%+v", got)
	}
	// The next refusal opens a new window.
	signals.record(refusal{reason: ReasonHostNotAllowed, executionID: "exec-flood", projectID: objectids.ProjectIDFromTestNumber(9), host: "x.example", port: 443})
	signals.Flush(true)
	if got := captured.all(); len(got) != 2 || got[1].Count != 1 || got[1].EventID == got[0].EventID {
		t.Fatalf("%+v", got)
	}
}

func TestARunOverItsByteLimitGivesAVolumeLimitSignal(t *testing.T) {
	h, signals, _, captured := newSignalHarness(t, func(o *Options) { o.RunMaxBytes = 1000 })
	echoRoute(t, h)
	auth := basic(h.token("exec-bytes", []string{"echo.example:8443"}, time.Hour))
	c, br := openTunnel(t, h, auth)
	defer func() { _ = c.Close() }()
	_, _ = c.Write(make([]byte, 400))
	if _, err := io.ReadFull(br, make([]byte, 400)); err != nil {
		t.Fatalf("400 bytes up and 400 down fit the budget: %v", err)
	}
	_, _ = c.Write(make([]byte, 400))
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadAll(br); err != nil && !isClosedErr(err) {
		t.Fatalf("read after the budget: %v", err)
	}
	h.expectRefused("echo.example:8443", auth, 403, ReasonRunByteLimit)
	signals.Flush(true)
	got := onlySignal(t, captured.all())
	if got.Type != refusalsignal.VolumeLimit || got.Reason != ReasonRunByteLimit || got.ExecutionID != "exec-bytes" ||
		got.ProjectID != objectids.ProjectIDFromTestNumber(9) || got.Host != "echo.example" || got.Port != 8443 {
		t.Fatalf("%+v", got)
	}
}

func TestTokenRefusalsGiveTokenInvalidWithTheClientKeyAndNoRun(t *testing.T) {
	h, signals, _, captured := newSignalHarness(t)
	allow := []string{"example.com"}
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	expired := h.tokenAt("exec-expired", allow, past, past.Add(time.Hour))
	h.expectRefused("example.com:443", basic(expired), 407, ReasonTokenExpired)
	h.expectRefused("example.com:443", "", 407, ReasonTokenMissing)
	h.expectRefused("example.com:443", basic("not-a-token"), 407, ReasonTokenInvalid)
	h.expectRefused("example.com:443", basic("not-a-token"), 407, ReasonTokenInvalid)
	signals.Flush(true)
	got := captured.all()
	if len(got) != 3 {
		t.Fatalf("want one signal per reason, got %+v", got)
	}
	counts := map[string]int64{}
	for _, s := range got {
		if s.Type != refusalsignal.TokenInvalid || s.ExecutionID != "" || !s.ProjectID.IsZero() || s.ClientKey != "127.0.0.1" ||
			s.Host != "example.com" || s.Port != 0 {
			t.Errorf("%+v", s)
		}
		counts[s.Reason] = s.Count
	}
	if counts[ReasonTokenExpired] != 1 || counts[ReasonTokenMissing] != 1 || counts[ReasonTokenInvalid] != 2 {
		t.Fatalf("%v", counts)
	}
}

func TestTheRunlessTableIsBounded(t *testing.T) {
	signals := NewSignals(time.Minute, nil)
	for n := range maxRunlessSignalKeys + 10 {
		signals.record(refusal{reason: ReasonTokenMissing, peer: fmt.Sprintf("10.%d.%d.1:1000", n/250, n%250)})
	}
	// A key already in the table still counts.
	signals.record(refusal{reason: ReasonTokenMissing, peer: "10.0.0.1:2000"})
	if signals.Overflow() != 10 || len(signals.runless) != maxRunlessSignalKeys || signals.runless[runlessSignalKey{ReasonTokenMissing, "10.0.0.1"}].signal.Count != 2 {
		t.Fatalf("overflow %d, entries %d", signals.Overflow(), len(signals.runless))
	}
}

func TestEveryRefusalReasonHasASignalType(t *testing.T) {
	for _, reason := range allReasons {
		typ, ok := refusalsignal.TypeOf(reason)
		if slices.Contains(refusalsignal.Unsignalled, reason) {
			if ok {
				t.Errorf("reason %s is not a policy refusal, yet has type %s", reason, typ)
			}
			continue
		}
		if !ok {
			t.Errorf("reason %s has no signal type", reason)
			continue
		}
		want := refusalsignal.HostRefused
		switch reason {
		case ReasonRunByteLimit, ReasonRunConnectionLimit:
			want = refusalsignal.VolumeLimit
		case ReasonTokenMissing, ReasonTokenInvalid, ReasonTokenExpired:
			want = refusalsignal.TokenInvalid
		}
		if typ != want {
			t.Errorf("reason %s: %s, want %s", reason, typ, want)
		}
	}
	if len(refusalsignal.Reasons())+len(refusalsignal.Unsignalled) != len(allReasons) {
		t.Errorf("the signal table holds %d reasons and %d unsignalled, the proxy %d",
			len(refusalsignal.Reasons()), len(refusalsignal.Unsignalled), len(allReasons))
	}
}

// Shutting down refuses nothing about the request: a draining refusal is
// counted on the proxy's metrics and raises no signal.
func TestADrainingRefusalRaisesNoSignal(t *testing.T) {
	h, signals, _, captured := newSignalHarness(t)
	h.srv.SetDraining()
	h.expectRefused("example.com:443", basic(h.token("exec-drain", []string{"example.com"}, time.Hour)), 503, ReasonDraining)
	signals.Flush(true)
	if got := captured.all(); len(got) != 0 {
		t.Fatalf("a draining refusal raised %+v", got)
	}
	if h.metrics.RefusalCount(ReasonDraining) != 1 {
		t.Fatalf("the draining refusal was not counted: %d", h.metrics.RefusalCount(ReasonDraining))
	}
}

func TestClientKey(t *testing.T) {
	for peer, want := range map[string]string{
		"203.0.113.9:4000":             "203.0.113.9",
		"[2001:db8:1:2:3::9]:4000":     "2001:db8:1:2::/64",
		"[::ffff:203.0.113.9]:4000":    "203.0.113.9",
		"not an address":               "",
		strings.Repeat("a", 10) + ":1": "",
	} {
		if got := ClientKey(peer); got != want {
			t.Errorf("%q: %q, want %q", peer, got, want)
		}
	}
}

func TestANilSignalsRecordsNothing(t *testing.T) {
	var signals *Signals
	signals.record(refusal{reason: ReasonHostNotAllowed})
	signals.Flush(true)
}

// A run Main would refuse (no project, an id outside its grammar) is keyed
// by the client instead, and a refusal with neither raises no signal.
func TestARefusalMainWouldRefuseIsKeyedByTheClientOrCounted(t *testing.T) {
	signals := NewSignals(time.Minute, time.Now)
	var got []Signal
	signals.SetSink(func(s []Signal) { got = append(got, s...) })
	signals.record(refusal{reason: ReasonHostNotAllowed, executionID: "exec-1", projectID: objectids.ProjectIDFromTestNumber(0), host: "a.example", peer: "203.0.113.9:4000"})
	signals.record(refusal{reason: ReasonHostNotAllowed, executionID: "a b", projectID: objectids.ProjectIDFromTestNumber(7), host: "b.example", peer: "203.0.113.9:4000"})
	signals.record(refusal{reason: ReasonHostNotAllowed, executionID: "exec-2", projectID: objectids.ProjectIDFromTestNumber(0), host: "c.example", peer: "not an address"})
	signals.Flush(true)
	if len(got) != 1 || got[0].ExecutionID != "" || !got[0].ProjectID.IsZero() || got[0].ClientKey != "203.0.113.9" || got[0].Count != 2 {
		t.Fatalf("%+v", got)
	}
	if signals.Unkeyed() != 1 {
		t.Fatalf("unkeyed %d", signals.Unkeyed())
	}
}
