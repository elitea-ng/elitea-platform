package signaltest

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// StalledIngest is a database whose transactions never begin and an
// ingester that is never reached: the request-path buffer's drain hangs on
// its first batch, as it would on a database that never answers.
type StalledIngest struct {
	release chan struct{}
	// Begins counts the drain's attempts to open a transaction.
	Begins atomic.Int64
}

var errStalledReleased = errors.New("stalled ingest released")

// Begin blocks until ctx ends or the test ends.
func (s *StalledIngest) Begin(ctx context.Context) (pgx.Tx, error) {
	s.Begins.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return nil, errStalledReleased
	}
}

// IngestBatch is never reached (Begin never returns a transaction).
func (s *StalledIngest) IngestBatch(context.Context, pgx.Tx, []securitysignal.Input) ([]securitysignal.BatchResult, error) {
	return nil, errStalledReleased
}

// StalledRefusalSink is the production access refusal sink
// (securitysignal.AccessRefusalSignals) over a running buffer whose ingest
// never returns. A request that waited for its signal would hang; the
// buffer is shut down when the test ends.
func StalledRefusalSink(t testing.TB) (accesssignal.Sink, *StalledIngest) {
	t.Helper()
	buffer, stalled := StalledBuffer(t)
	return securitysignal.AccessRefusalSignals{Buffer: buffer}, stalled
}

// StalledBuffer is a running request-path buffer whose ingest never
// returns, for a producer that offers to the buffer itself (the egress
// guard's observer, securitysignal.EgressRefusalSignals). It is shut down
// when the test ends.
func StalledBuffer(t testing.TB) (*securitysignal.Buffer, *StalledIngest) {
	t.Helper()
	stalled := &StalledIngest{release: make(chan struct{})}
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: stalled, DB: stalled})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go buffer.Run(ctx)
	t.Cleanup(func() {
		close(stalled.release)
		shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = buffer.Shutdown(shutdown)
		cancel()
	})
	return buffer, stalled
}

// RequireRefusalsNeverWait serves n refusals one at a time, each under its
// own deadline, and fails the test when one answers a status accept refuses
// or does not answer inside the deadline. It then waits for the stalled
// drain to try its first write, so the flood is known to have reached the
// buffer: a request that waited for its signal would have hung above.
// serve answers the status of one request run under ctx.
func RequireRefusalsNeverWait(t testing.TB, stalled *StalledIngest, n int, deadline time.Duration,
	serve func(ctx context.Context, index int) int, accept func(status int) bool,
) {
	t.Helper()
	for index := 0; index < n; index++ {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		done := make(chan int, 1)
		go func() { done <- serve(ctx, index) }()
		select {
		case status := <-done:
			if !accept(status) {
				cancel()
				t.Fatalf("refusal %d answered %d", index, status)
			}
		case <-ctx.Done():
			cancel()
			t.Fatalf("refusal %d did not answer inside %s", index, deadline)
		}
		cancel()
	}
	// A pre-authentication entry reaches its budget on the drain's tick;
	// the drain then hangs on the stalled database, which the requests above
	// never noticed.
	for wait := time.Now().Add(5 * time.Second); stalled.Begins.Load() == 0; {
		if time.Now().After(wait) {
			t.Fatal("the drain never tried to write: the stalled ingest was not exercised")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// StatusIs accepts exactly the statuses given.
func StatusIs(want ...int) func(int) bool {
	return func(status int) bool { return slices.Contains(want, status) }
}
