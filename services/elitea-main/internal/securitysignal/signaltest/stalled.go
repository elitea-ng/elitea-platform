package signaltest

import (
	"context"
	"errors"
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
	return securitysignal.AccessRefusalSignals{Buffer: buffer}, stalled
}
