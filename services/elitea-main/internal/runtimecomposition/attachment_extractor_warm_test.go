package runtimecomposition

import (
	"context"
	"testing"
	"time"
)

// The warm-up does not start before the first readiness pass, starts after it,
// and never starts when the process ends first.
func TestWarmAfterReadyWaitsForTheFirstReadinessPass(t *testing.T) {
	ready := make(chan struct{})
	started := make(chan struct{})
	go warmAfterReady(context.Background(), ready, func() { close(started) })

	select {
	case <-started:
		t.Fatal("the warm-up started before the first readiness pass")
	case <-time.After(100 * time.Millisecond):
	}
	close(ready)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the warm-up did not start after the first readiness pass")
	}
}

func TestWarmAfterReadyWithoutAGateStartsAtOnce(t *testing.T) {
	started := make(chan struct{})
	go warmAfterReady(context.Background(), nil, func() { close(started) })
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("a nil gate must not hold the warm-up back")
	}
}

func TestWarmAfterReadyEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		warmAfterReady(ctx, make(chan struct{}), func() { t.Error("the warm-up ran after the context ended") })
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("warmAfterReady did not return when the context ended")
	}
}
