package runtimecomposition

import (
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"testing"
)

// referenceHistory is the eviction the wake bus had before its history became
// a ring: a slice whose first element leaves when it is full.
type referenceHistory struct {
	highWater map[string]uint64
	keys      []string
}

func (r *referenceHistory) dispatch(wake executionReplayWake) {
	key := wake.key()
	if wake.Cursor > r.highWater[key] {
		if _, exists := r.highWater[key]; !exists {
			if len(r.keys) == executionReplayWakeHistorySize {
				delete(r.highWater, r.keys[0])
				copy(r.keys, r.keys[1:])
				r.keys = r.keys[:len(r.keys)-1]
			}
			r.keys = append(r.keys, key)
		}
		r.highWater[key] = wake.Cursor
	}
}

// The ring evicts the same keys in the same order as the slice it replaced,
// over a long run of new keys, repeated keys and stale cursors.
func TestReplayWakeHistoryRingEvictsLikeTheSlice(t *testing.T) {
	bus := newTestReplayWakeBus(t, &fakeWakeBroker{})
	reference := &referenceHistory{highWater: map[string]uint64{}}
	random := rand.New(rand.NewSource(11))
	steps := executionReplayWakeHistorySize*3 + 123
	for i := 0; i < steps; i++ {
		// Mostly new executions, some repeats of recent ones, some stale cursors.
		execution := i
		if random.Intn(4) == 0 && i > 10 {
			execution = i - 1 - random.Intn(10)
		}
		wake := executionReplayWake{
			ProjectID:   "00000000-0000-4000-8000-000000000042",
			ExecutionID: fmt.Sprintf("execution-%d", execution),
			Cursor:      uint64(1 + random.Intn(50)),
		}
		bus.dispatch(wake)
		reference.dispatch(wake)
		if i%97 == 0 || i == steps-1 {
			bus.mu.Lock()
			same := len(bus.highWater) == len(reference.highWater)
			for key, cursor := range reference.highWater {
				if bus.highWater[key] != cursor {
					same = false
					break
				}
			}
			size := len(bus.highWater)
			bus.mu.Unlock()
			if !same {
				t.Fatalf("step %d: the ring and the slice hold different keys (%d, %d)", i, size, len(reference.highWater))
			}
		}
	}
	bus.mu.Lock()
	defer bus.mu.Unlock()
	if len(bus.highWater) != executionReplayWakeHistorySize || bus.historyLen != executionReplayWakeHistorySize {
		t.Fatalf("history holds %d keys (ring %d), want %d", len(bus.highWater), bus.historyLen, executionReplayWakeHistorySize)
	}
}

// A wake that arrives for a waiting stream still reaches it when the history
// is full and rolling over: the ring changes what is remembered, not who is told.
func TestReplayWakeStillReachesWaitersWhenTheHistoryRollsOver(t *testing.T) {
	bus := newTestReplayWakeBus(t, &fakeWakeBroker{})
	const project = "00000000-0000-4000-8000-000000000042"
	for i := 0; i < executionReplayWakeHistorySize+5; i++ {
		bus.dispatch(executionReplayWake{ProjectID: project, ExecutionID: fmt.Sprintf("old-%d", i), Cursor: 1})
	}
	key := executionReplayWake{ProjectID: project, ExecutionID: "live"}.key()
	waiter := make(chan struct{}, 1)
	bus.mu.Lock()
	bus.waiters[key] = map[uint64]chan struct{}{1: waiter}
	bus.mu.Unlock()
	bus.dispatch(executionReplayWake{ProjectID: project, ExecutionID: "live", Cursor: 3})
	select {
	case <-waiter:
	default:
		t.Fatal("a waiter was not woken after the history rolled over")
	}
}

// BenchmarkReplayWakeDispatchNewKeys measures a dispatch of a key the bus has
// not seen while its history is full: the case that moved 4095 keys each time.
func BenchmarkReplayWakeDispatchNewKeys(b *testing.B) {
	bus, err := newExecutionReplayWakeBus(&fakeWakeBroker{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < executionReplayWakeHistorySize; i++ {
		bus.dispatch(executionReplayWake{ProjectID: "00000000-0000-4000-8000-000000000042", ExecutionID: fmt.Sprintf("seed-%d", i), Cursor: 1})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bus.dispatch(executionReplayWake{ProjectID: "00000000-0000-4000-8000-000000000042", ExecutionID: fmt.Sprintf("run-%d", i), Cursor: 1})
	}
}
