package auditexport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestClassifyFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want FailureClass
	}{
		"success":                   {nil, FailureNone},
		"an acknowledgement hold":   {fmt.Errorf("x: %w", ErrAwaitingAck), FailureNone},
		"the back-off wait":         {errBackingOff, FailureNone},
		"a webhook 401":             {fmt.Errorf("send: %w", &ReceiverStatusError{Status: http.StatusUnauthorized}), FailureCredentialRefused},
		"a webhook 403":             {&ReceiverStatusError{Status: http.StatusForbidden}, FailureCredentialRefused},
		"a refused token request":   {fmt.Errorf("token: %w", ErrCredentialRefused), FailureCredentialRefused},
		"a gRPC Unauthenticated":    {status.Error(codes.Unauthenticated, "no"), FailureCredentialRefused},
		"a gRPC PermissionDenied":   {fmt.Errorf("otlp: %w", status.Error(codes.PermissionDenied, "no")), FailureCredentialRefused},
		"a content refusal (400)":   {&PermanentError{Err: &ReceiverStatusError{Status: http.StatusBadRequest}}, FailurePermanent},
		"a 503":                     {&ReceiverStatusError{Status: http.StatusServiceUnavailable}, FailureTransient},
		"a 404":                     {&ReceiverStatusError{Status: http.StatusNotFound}, FailureTransient},
		"a gRPC Unavailable":        {status.Error(codes.Unavailable, "down"), FailureTransient},
		"a connection error":        {errors.New("dial tcp: connection refused"), FailureTransient},
		"a HEC acknowledgement 401": {fmt.Errorf("the HEC acknowledgement endpoint: %w", &ReceiverStatusError{Status: http.StatusUnauthorized}), FailureCredentialRefused},
	} {
		if got := ClassifyFailure(tc.err); got != tc.want {
			t.Errorf("%s: ClassifyFailure = %q, want %q", name, got, tc.want)
		}
	}
}

func TestSinkBackoffDoublesToTheCap(t *testing.T) {
	b := sinkBackoff{base: 5 * time.Second, cap: time.Minute}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute}
	for i, w := range want {
		if got := b.wait(i + 1); got != w {
			t.Fatalf("wait after failure %d = %s, want %s", i+1, got, w)
		}
	}
	if got := b.wait(10_000); got != time.Minute {
		t.Fatalf("a long outage waits %s, want the cap", got)
	}
}

func TestMaxBackoffOptionIsBounded(t *testing.T) {
	for _, ok := range []string{"5s", "30s", "5m", "1h"} {
		if err := checkMaxBackoff(map[string]any{OptionMaxBackoff: ok}); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []any{"1s", "2h", "soon", 30, true} {
		if err := checkMaxBackoff(map[string]any{OptionMaxBackoff: bad}); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := checkMaxBackoff(nil); err != nil {
		t.Fatalf("no option refused: %v", err)
	}
	if got := SinkMaxBackoff(map[string]any{OptionMaxBackoff: "90s"}); got != 90*time.Second {
		t.Fatalf("SinkMaxBackoff = %s", got)
	}
	if got := SinkMaxBackoff(nil); got != DefaultSinkMaxBackoff {
		t.Fatalf("the default cap = %s", got)
	}
}

func TestASinksFileTakesMaxBackoffOnAnyType(t *testing.T) {
	path, _ := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[
	  {"name":"siem_eu","type":"webhook","url":"https://siem.example.invalid/in","keysFile":"keys.json","options":{"max_backoff":"30s"}},
	  {"name":"otel","type":"otlp","endpoint":"https://otel.example.invalid","headersFile":"headers.json","options":{"protocol":"http","max_backoff":"1h"}}
	]}`)
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path})); err != nil {
		t.Fatalf("max_backoff refused: %v", err)
	}
	bad, _ := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[
	  {"name":"siem_eu","type":"webhook","url":"https://siem.example.invalid/in","keysFile":"keys.json","options":{"max_backoff":"2h"}}
	]}`)
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: bad})); err == nil {
		t.Fatal("a max_backoff above the bound was accepted")
	}
}

// scriptedSink answers each Send with the next error of its script.
type scriptedSink struct {
	mu     sync.Mutex
	errs   []error
	offers int
}

func (*scriptedSink) Name() string { return "scripted" }
func (s *scriptedSink) Send(context.Context, []Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offers++
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

type observedHealth struct{ classes []FailureClass }

func (o *observedHealth) Observe(_ context.Context, _ string, class FailureClass, _ time.Time) {
	o.classes = append(o.classes, class)
}

func TestThePipelineBacksOffAFailingSinkAndResetsOnSuccess(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	refused := &ReceiverStatusError{Status: http.StatusUnauthorized}
	inner := &scriptedSink{errs: []error{refused, refused, nil}}
	health := &observedHealth{}
	sink := Wrap(inner, PipelineConfig{Health: health, BaseBackoff: 5 * time.Second, MaxBackoff: time.Minute,
		Now: func() time.Time { return now }})
	ctx := context.Background()

	if err := sink.Send(ctx, testEvents(1, 1)); ClassifyFailure(err) != FailureCredentialRefused {
		t.Fatalf("first offer: %v", err)
	}
	// Inside the wait: nothing is sent, and the wait is not a failure.
	now = now.Add(4 * time.Second)
	if err := sink.Send(ctx, testEvents(1, 1)); !IsBackingOff(err) || !isHeld(err) || inner.offers != 1 {
		t.Fatalf("inside the wait: %v, %d offers", err, inner.offers)
	}
	now = now.Add(time.Second)
	if err := sink.Send(ctx, testEvents(1, 1)); ClassifyFailure(err) != FailureCredentialRefused || inner.offers != 2 {
		t.Fatalf("after the first wait: %v, %d offers", err, inner.offers)
	}
	// The second wait is twice the first.
	now = now.Add(9 * time.Second)
	if err := sink.Send(ctx, testEvents(1, 1)); !IsBackingOff(err) {
		t.Fatalf("inside the second wait: %v", err)
	}
	now = now.Add(time.Second)
	if err := sink.Send(ctx, testEvents(1, 1)); err != nil || inner.offers != 3 {
		t.Fatalf("after the second wait: %v, %d offers", err, inner.offers)
	}
	// A success resets the back-off: the next offer goes out at once.
	if err := sink.Send(ctx, testEvents(1, 2)); err != nil || inner.offers != 4 {
		t.Fatalf("after a success: %v, %d offers", err, inner.offers)
	}
	want := []FailureClass{FailureCredentialRefused, FailureCredentialRefused, FailureNone, FailureNone}
	if fmt.Sprint(health.classes) != fmt.Sprint(want) {
		t.Fatalf("observed %v, want %v (a wait is never observed)", health.classes, want)
	}
}

// slowSink fails every offer and moves the clock by took while it sends: a
// receiver that answers at the end of the export timeout.
type slowSink struct {
	now    *time.Time
	took   time.Duration
	err    error
	offers int
}

func (*slowSink) Name() string { return "slow" }
func (s *slowSink) Send(context.Context, []Event) error {
	s.offers++
	*s.now = s.now.Add(s.took)
	return s.err
}

// The back-off starts when the receiver answers, not when the offer started:
// a receiver that answers after 30 s still gets its full 5 s wait.
func TestTheBackoffStartsWhenTheReceiverAnswers(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	inner := &slowSink{now: &now, took: 30 * time.Second, err: errors.New("receiver timed out")}
	health := &timedHealth{}
	sink := Wrap(inner, PipelineConfig{Health: health, BaseBackoff: 5 * time.Second, MaxBackoff: time.Minute,
		Now: func() time.Time { return now }})
	ctx := context.Background()
	start := now
	if err := sink.Send(ctx, testEvents(1, 1)); ClassifyFailure(err) != FailureTransient {
		t.Fatalf("first offer: %v", err)
	}
	if want := start.Add(30 * time.Second); len(health.at) != 1 || !health.at[0].Equal(want) {
		t.Fatalf("observed at %v, want the time of the answer %v", health.at, want)
	}
	now = now.Add(4 * time.Second)
	if err := sink.Send(ctx, testEvents(1, 1)); !IsBackingOff(err) || inner.offers != 1 {
		t.Fatalf("4 s after the answer: %v, %d offers; want the wait", err, inner.offers)
	}
	now = now.Add(time.Second)
	if _ = sink.Send(ctx, testEvents(1, 1)); inner.offers != 2 {
		t.Fatalf("5 s after the answer: %d offers, want the second offer", inner.offers)
	}
}

type timedHealth struct{ at []time.Time }

func (o *timedHealth) Observe(_ context.Context, _ string, _ FailureClass, at time.Time) {
	o.at = append(o.at, at)
}

// A content refusal is about one event: it never makes the sink wait, so
// the other streams and partitions of the sink go on while the refused
// event counts toward its dead letter.
func TestAContentRefusalDoesNotHoldTheSinkBack(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	refused := &PermanentError{Err: &ReceiverStatusError{Status: http.StatusUnprocessableEntity}}
	inner := &scriptedSink{errs: []error{refused, nil}}
	sink := Wrap(inner, PipelineConfig{BaseBackoff: 5 * time.Second, MaxBackoff: time.Minute,
		Now: func() time.Time { return now }})
	ctx := context.Background()
	if err := sink.Send(ctx, testEvents(1, 1)); ClassifyFailure(err) != FailurePermanent {
		t.Fatalf("first offer: %v", err)
	}
	// Another stream's event, at once: it is offered, not held.
	if err := sink.Send(ctx, testEvents(1, 2)); err != nil || inner.offers != 2 {
		t.Fatalf("after a content refusal: %v, %d offers; want an offer at once", err, inner.offers)
	}
}

func TestARefusedCredentialIsNeverDeadLettered(t *testing.T) {
	letters := &countingDeadLetters{}
	inner := &scriptedSink{}
	for range 3 * DefaultMaxPermanentAttempts {
		inner.errs = append(inner.errs, &ReceiverStatusError{Status: http.StatusForbidden})
	}
	sink := Wrap(inner, PipelineConfig{DeadLetters: letters})
	for range 3 * DefaultMaxPermanentAttempts {
		_ = sink.Send(context.Background(), testEvents(1, 1))
	}
	if letters.n != 0 {
		t.Fatalf("a refused credential was dead-lettered %d times", letters.n)
	}
}

type countingDeadLetters struct{ n int }

func (c *countingDeadLetters) RecordDeadLetters(_ context.Context, _ string, events []Event, _ string, _ int) error {
	c.n += len(events)
	return nil
}

// A re-drive marks the dead letters of the streams a relay serves: the
// security audit stream always, the others only when they are exported.
func TestServedStreamsFollowTheConfiguration(t *testing.T) {
	if got := (*Service)(nil).ServedStreams(); got != nil {
		t.Fatalf("no export serves %v, want none", got)
	}
	got := (&Service{cfg: Config{AuditEvents: true, SecuritySignals: true}}).ServedStreams()
	want := []string{StreamSecurityAudit, StreamAdminAudit, StreamSecuritySignals}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("served streams %v, want %v", got, want)
	}
}
