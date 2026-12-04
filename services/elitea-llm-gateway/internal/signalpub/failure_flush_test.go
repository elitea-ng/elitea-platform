package signalpub

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// recordingFailureStore records each write; err fails the next writes.
type recordingFailureStore struct {
	mu     sync.Mutex
	writes []map[string]int64
	err    error
	block  chan struct{}
}

func (s *recordingFailureStore) UpsertPublishFailures(ctx context.Context, _ string, counts, _ map[string]int64, _ time.Time) error {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.writes = append(s.writes, maps.Clone(counts))
	return nil
}

func (s *recordingFailureStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.writes)
}

func refusedPublisher(t *testing.T) *Publisher {
	t.Helper()
	refused := &fakeTransport{err: &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}}
	return newTestPublisher(t, Config{Transport: func() Transport { return refused }})
}

func TestLostAddsDropsAndFailuresByType(t *testing.T) {
	block := make(chan struct{})
	tr := &fakeTransport{block: block, err: errors.New("nats: timeout"), entered: make(chan struct{}, 1)}
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, BufferSize: 1, Workers: 1})
	p.Publish(testSignal(t, 1, "content.provider_refusal")) // taken by the worker
	<-tr.entered
	p.Publish(testSignal(t, 2, "content.provider_refusal")) // queued
	p.Publish(testSignal(t, 3, "content.provider_refusal")) // buffer full: dropped
	close(block)
	waitFor(t, func() bool { return p.Lost()["content.provider_refusal"] == 3 })
	if countOf(p.Dropped(), "content.provider_refusal", ReasonBufferFull) != 1 {
		t.Fatalf("dropped = %+v", p.Dropped())
	}
}

// TestFlushErrorNeverBlocksPublishAndTheNextFlushRetries: a database that
// fails (or hangs) leaves Publish untouched, and the next flush writes the
// same counts again.
func TestFlushErrorNeverBlocksPublishAndTheNextFlushRetries(t *testing.T) {
	p := refusedPublisher(t)
	store := &recordingFailureStore{err: errors.New("connection refused"), block: make(chan struct{})}
	f := NewFailureFlusher(FailureFlusherConfig{Publisher: p, Store: store, ReplicaID: "gw-a", Logger: discard(), Interval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()

	// The store hangs: publishing stays instant.
	start := time.Now()
	for n := range 100 {
		p.Publish(testSignal(t, n, "content.provider_refusal"))
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("100 publishes took %s while the database hung", d)
	}
	waitFor(t, func() bool { return p.Lost()["content.provider_refusal"] == 100 })
	close(store.block) // the database answers now, with an error
	cancel()
	<-done
	if store.count() != 0 {
		t.Fatalf("a failing store recorded %d writes", store.count())
	}

	// The database is back: the next flush writes the counts it could not.
	store.mu.Lock()
	store.err = nil
	store.mu.Unlock()
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.count() != 1 || store.writes[0]["content.provider_refusal"] != 100 {
		t.Fatalf("writes = %+v", store.writes)
	}
	// Unchanged counts are not written again.
	if err := f.Flush(context.Background()); err != nil || store.count() != 1 {
		t.Fatalf("an unchanged count was written again: %d %v", store.count(), err)
	}
}

func TestFlushRefreshesUnchangedCountsWithinTheStaleBound(t *testing.T) {
	p := refusedPublisher(t)
	p.Publish(testSignal(t, 1, "egress.host_refused"))
	waitFor(t, func() bool { return p.Lost()["egress.host_refused"] == 1 })
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	store := &recordingFailureStore{}
	f := NewFailureFlusher(FailureFlusherConfig{Publisher: p, Store: store, ReplicaID: "gw-a", Logger: discard(), Now: func() time.Time { return now }})
	_ = f.Flush(context.Background())
	now = now.Add(FailureRefreshInterval - time.Second)
	_ = f.Flush(context.Background())
	if store.count() != 1 {
		t.Fatalf("writes = %d before the refresh interval", store.count())
	}
	now = now.Add(time.Second)
	_ = f.Flush(context.Background())
	if store.count() != 2 {
		t.Fatalf("writes = %d after the refresh interval, want a refresh", store.count())
	}
}

func TestNoFlusherWithoutAPublisherOrAStore(t *testing.T) {
	if NewFailureFlusher(FailureFlusherConfig{Store: &recordingFailureStore{}}) != nil {
		t.Fatal("a flusher without a publisher")
	}
	var f *FailureFlusher
	f.Run(context.Background())
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaIDIsPerProcessAndBounded(t *testing.T) {
	long := func() (string, error) { return strings.Repeat("p", 300), nil }
	a, b := replicaID(long), replicaID(long)
	if a == b || len(a) > 128 || !strings.HasPrefix(a, strings.Repeat("p", 100)+"-") {
		t.Fatalf("replica ids %q %q", a, b)
	}
	none := replicaID(func() (string, error) { return "", errors.New("no host name") })
	if !strings.HasPrefix(none, "gateway-") || len(none) != len("gateway-")+12 {
		t.Fatalf("replica id without a host name = %q", none)
	}
	if NewReplicaID() == "" {
		t.Fatal("empty replica id")
	}
}
