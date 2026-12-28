package upgrade_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// killed is what a hook panics with: a process that is killed writes nothing
// more, and a panic that nothing recovers in the code under test is the same.
type killed struct{ point string }

type harness struct {
	t     *testing.T
	w     *upgradetest.World
	store *upgradetest.MemStore
	clock *upgradetest.Clock
	out   *bytes.Buffer
	seen  upgrade.StoredObjectsInput

	mu     sync.Mutex
	runIDs int
	hooks  upgrade.Hooks
	mutate func(*upgrade.Deps)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t: t, w: upgradetest.NewWorld(), store: upgradetest.NewMemStore(), clock: upgradetest.NewClock(), out: &bytes.Buffer{}}
}

func (h *harness) deps() upgrade.Deps {
	d := upgradetest.Deps(h.w, h.store)
	d.Clock = h.clock
	d.Out = h.out
	d.Stored = upgradetest.FakeStored{W: h.w, Seen: &h.seen}
	d.Hooks = h.hooks
	d.NewRunID = func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.runIDs++
		return fmt.Sprintf("%012x", h.runIDs)
	}
	level := slog.LevelError
	if os.Getenv("UPGRADE_TEST_LOG") != "" {
		level = slog.LevelDebug
	}
	d.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if h.mutate != nil {
		h.mutate(&d)
	}
	return d
}

func (h *harness) orch() *upgrade.Orchestrator {
	h.t.Helper()
	o, err := upgrade.New(h.deps())
	require.NoError(h.t, err)
	return o
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// run calls fn and reports whether a hook killed it.
func (h *harness) try(fn func(*upgrade.Orchestrator) error) (wasKilled bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(killed); ok {
				wasKilled = true
				return
			}
			if s, ok := r.(string); ok && s == "kill in the swap" {
				wasKilled = true
				return
			}
			panic(r)
		}
	}()
	return false, fn(h.orch())
}

func (h *harness) upgrade() error {
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(h.t)) })
	require.False(h.t, wasKilled, "the run was killed")
	return err
}

func (h *harness) open() error {
	wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Open(ctxT(h.t)) })
	require.False(h.t, wasKilled, "the open step was killed")
	return err
}

// killAt kills the next run at the point: "before:<step>" or "after:<step>".
func (h *harness) killAt(point string) {
	var once sync.Once
	h.hooks = upgrade.Hooks{
		BeforeStep: func(step string) {
			if "before:"+step == point {
				once.Do(func() { panic(killed{point}) })
			}
		},
		AfterStep: func(step string) {
			if "after:"+step == point {
				once.Do(func() { panic(killed{point}) })
			}
		},
	}
}

func (h *harness) noKill() { h.hooks = upgrade.Hooks{} }

func exitOf(t *testing.T, err error, want int) {
	t.Helper()
	require.Equal(t, want, upgrade.ExitCode(err), "exit code of %v", err)
}

func (h *harness) latest() upgrade.Run {
	h.t.Helper()
	r := h.store.Latest()
	require.NotNil(h.t, r)
	return *r
}

func fencedReplicas(w *upgradetest.World) map[string]int {
	out := map[string]int{}
	w.With(func() {
		for k, v := range w.Replicas {
			out[k] = v
		}
	})
	return out
}

func (h *harness) names() map[string]bool {
	out := map[string]bool{}
	h.w.With(func() {
		for k, v := range h.w.Names {
			if v {
				out[k] = true
			}
		}
	})
	return out
}

// original is the world as the old release left it.
func original() map[string]int {
	return map[string]int{"main": 2, "scheduler": 1, "pgbouncer": 1, "worker": 3, "llm-gateway": 2, "web": 2}
}

func (h *harness) requireOriginalWorld() {
	h.t.Helper()
	require.Equal(h.t, original(), fencedReplicas(h.w), "the old servers are back with their saved counts")
	require.Equal(h.t, map[string]bool{"app": true, "app_agentstate": true}, h.names(), "the originals have their names and no copy is left")
	h.w.With(func() {
		require.True(h.t, h.w.Allow["app"] && h.w.Allow["app_agentstate"], "the originals accept connections again")
		require.False(h.t, h.w.Maintenance, "the maintenance value is back")
		require.False(h.t, h.w.Converted)
	})
}

func (h *harness) requireSwappedWorld() {
	h.t.Helper()
	require.Equal(h.t, map[string]bool{"app": true, "app_agentstate": true, "app_pre_guid": true, "app_agentstate_pre_guid": true}, h.names())
	h.w.With(func() {
		require.True(h.t, h.w.Converted)
		require.True(h.t, h.w.Allow["app"], "the new database is open")
		require.False(h.t, h.w.Allow["app_pre_guid"], "the old database refuses connections")
		require.Zero(h.t, h.w.Streams, "the command streams were purged")
	})
}

func itoa(n int) string { return strconv.Itoa(n) }
