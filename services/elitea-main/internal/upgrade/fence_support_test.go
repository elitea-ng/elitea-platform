package upgrade

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// memLedger is a Ledger in memory with the rule of the real one: the first
// value saved under a key stays.
type memLedger struct {
	mu sync.Mutex
	m  map[[3]string][]byte
}

func newMemLedger() *memLedger { return &memLedger{m: map[[3]string][]byte{}} }

func (l *memLedger) SaveOnce(_ context.Context, scope Scope, kind, key string, value []byte) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := [3]string{string(rune('0' + scope)), kind, key}
	if old, ok := l.m[k]; ok {
		return old, nil
	}
	l.m[k] = append([]byte(nil), value...)
	return l.m[k], nil
}

func (l *memLedger) Saved(_ context.Context, scope Scope, kind string) (map[string][]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range l.m {
		if k[0] == string(rune('0'+scope)) && k[1] == kind {
			out[k[2]] = append([]byte(nil), v...)
		}
	}
	return out, nil
}

// fenceEnv is an Env for a fence test, with a short watch interval.
func fenceEnv(t *testing.T, ledger Ledger) Env {
	t.Helper()
	b := DefaultBounds()
	b.WatchEvery = 5 * time.Millisecond
	return Env{Ledger: ledger, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Bounds: b}
}

// fastFence makes the polls of a fence short.
func fastFence(f Fence) *fence {
	x := f.(*fence)
	x.poll = time.Millisecond
	x.sleep = func(ctx context.Context, _ time.Duration) error {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Millisecond):
			return nil
		}
	}
	switch p := x.p.(type) {
	case *kubePlatform:
		p.poll, p.sleep = x.poll, x.sleep
	case *enginePlatform:
		p.poll, p.sleep = x.poll, x.sleep
	case *processPlatform:
		p.poll, p.sleep = x.poll, x.sleep
	}
	return x
}

// tctx is a context that ends: a fence that never settles fails the test, and
// does not hold it for the length of the test binary's own timeout.
func tctx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}
