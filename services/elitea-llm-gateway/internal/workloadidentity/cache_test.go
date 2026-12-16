package workloadidentity

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

type fixedClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fixedClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fixedClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestCacheFirstCallerCancelDoesNotFailWaiters: the shared exchange runs on a
// detached context, so the caller that started it can leave without failing
// the other callers.
func TestCacheFirstCallerCancelDoesNotFailWaiters(t *testing.T) {
	clock := &fixedClock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	c := newCredentialCache(clock.now)
	started, release := make(chan struct{}), make(chan struct{})
	exchange := func(ctx context.Context) (*material, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return newMaterial(clock.now().Add(time.Hour), "tok"), nil
	}
	first, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, _, err := c.get(first, "k", exchange)
		firstErr <- err
	}()
	<-started
	waiter := make(chan error, 1)
	go func() {
		parts, _, err := c.get(context.Background(), "k", exchange)
		if err == nil && parts[0] != "tok" {
			err = fmt.Errorf("parts = %v", parts)
		}
		waiter <- err
	}()
	cancel()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: err = %v, want its own cancellation", err)
	}
	close(release)
	if err := <-waiter; err != nil {
		t.Fatalf("waiter failed with the first caller's cancellation: %v", err)
	}
}

// TestCacheServesValidEntryWhenRefreshFails: inside the refresh window a
// failed refresh serves the still-valid entry; after expiry it fails.
func TestCacheServesValidEntryWhenRefreshFails(t *testing.T) {
	clock := &fixedClock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	c := newCredentialCache(clock.now)
	ctx := context.Background()
	if _, _, err := c.get(ctx, "k", func(context.Context) (*material, error) {
		return newMaterial(clock.now().Add(time.Hour), "old"), nil
	}); err != nil {
		t.Fatal(err)
	}
	refused := func(context.Context) (*material, error) { return nil, ErrExchange }
	clock.add(57 * time.Minute)
	parts, _, err := c.get(ctx, "k", refused)
	if err != nil || parts[0] != "old" {
		t.Fatalf("refresh failure before expiry: parts=%v err=%v, want the valid entry", parts, err)
	}
	clock.add(4 * time.Minute)
	if _, _, err := c.get(ctx, "k", refused); !errors.Is(err, ErrExchange) {
		t.Fatalf("refresh failure after expiry: err = %v, want ErrExchange", err)
	}
}

// TestCacheFullEvictsTheSoonestExpiry: a full cache still stores a new entry.
func TestCacheFullEvictsTheSoonestExpiry(t *testing.T) {
	clock := &fixedClock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	c := newCredentialCache(clock.now)
	ctx := context.Background()
	for i := range maxCacheEntries {
		exp := clock.now().Add(time.Hour + time.Duration(i)*time.Second)
		if _, _, err := c.get(ctx, fmt.Sprint("probe-", i), func(context.Context) (*material, error) {
			return newMaterial(exp, "p"), nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := c.get(ctx, "row", func(context.Context) (*material, error) {
		return newMaterial(clock.now().Add(time.Hour), "row"), nil
	}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.entries["row"]
	_, evicted := c.entries["probe-0"]
	n := len(c.entries)
	c.mu.Unlock()
	if !kept || evicted || n != maxCacheEntries {
		t.Fatalf("row kept=%v probe-0 kept=%v size=%d", kept, evicted, n)
	}
}
