package runtimecomposition

import (
	"fmt"
	"testing"
	"time"
)

// The wake history of the replay bus drops its oldest key with a `copy` of the
// whole slice under the mutex (#4883). Once the history is full, every new
// key moves executionReplayWakeHistorySize-1 entries: the cost of one
// dispatch is the size of the history, not a constant.
//
// The check compares the cost of one dispatch at four sizes of input. The
// keys are made before the clock starts and each size is measured five times;
// the smallest run counts, which a busy machine does not make smaller. There
// is no limit in seconds: the bound is the growth between sizes. With a
// constant cost per dispatch the cost per dispatch at 10,000 keys is the one
// at 100 keys (a map that grows costs a little more); a bound of 3 times
// leaves room for that and for the noise of the machine.
func TestReplayWakeCostOfOneDispatchDoesNotGrowWithTheNumberOfKeys(t *testing.T) {
	sizes := []int{10, 100, 1000, 10000}
	perDispatch := make([]time.Duration, len(sizes))
	for i, size := range sizes {
		keys := make([]executionReplayWake, size)
		for k := range keys {
			keys[k] = executionReplayWake{
				ProjectID:   "00000000-0000-4000-8000-000000000042",
				ExecutionID: fmt.Sprintf("execution-%d", k),
				Cursor:      1,
			}
		}
		best := time.Duration(1<<63 - 1)
		for run := 0; run < 5; run++ {
			bus := newTestReplayWakeBus(t, &fakeWakeBroker{})
			started := time.Now()
			for _, wake := range keys {
				bus.dispatch(wake)
			}
			best = min(best, time.Since(started))
		}
		perDispatch[i] = best / time.Duration(size)
		t.Logf("%6d keys: %v per dispatch", size, perDispatch[i])
	}
	expectedScalingFailure(t, "#4842 (the history becomes a ring buffer)", func() error {
		const allowed = 3.0
		base := max(perDispatch[1], time.Nanosecond)
		last := perDispatch[len(perDispatch)-1]
		if growth := float64(last) / float64(base); growth > allowed {
			return fmt.Errorf("a dispatch at %d keys costs %.1f times a dispatch at %d keys (allowed %.1f)",
				sizes[len(sizes)-1], growth, sizes[1], allowed)
		}
		return nil
	})
}

// expectedScalingFailure runs a scaling check that is known to fail until the
// issue named in fixedBy lands. The failure is logged. When the check passes,
// the mark is out of date: the test fails and says to remove it.
func expectedScalingFailure(t *testing.T, fixedBy string, check func() error) {
	t.Helper()
	err := check()
	if err == nil {
		t.Fatalf("the cost now grows within its bound: remove the expected-failure mark (it waited for %s)", fixedBy)
	}
	t.Logf("expected failure until %s: %v", fixedBy, err)
}
