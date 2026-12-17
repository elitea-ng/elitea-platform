package spi_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// The local locker holds a key for one holder at a time, keys apart, and a
// waiter gives up with its context.
func TestLocalLockerSerialisesOneKey(t *testing.T) {
	t.Parallel()
	locker := spi.NewLocalLocker()
	var inside, most atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := locker.LockKey(context.Background(), "wiki")
			if err != nil {
				t.Error(err)
				return
			}
			now := inside.Add(1)
			for {
				seen := most.Load()
				if now <= seen || most.CompareAndSwap(seen, now) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			inside.Add(-1)
			unlock()
		}()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d holders at once", most.Load())
	}
	held, _ := locker.LockKey(context.Background(), "a")
	other, err := locker.LockKey(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	other()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := locker.LockKey(ctx, "a"); err == nil {
		t.Fatal("a held key was taken twice")
	}
	held()
}
