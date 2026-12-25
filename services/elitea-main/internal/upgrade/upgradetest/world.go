package upgradetest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// World is the outside that the fakes change and that a test reads: the
// replica counts, the database names, the maintenance setting, and the order of
// every call.
type World struct {
	mu sync.Mutex

	calls  []string
	once   map[string]error
	always map[string]error

	// Replicas are the live replica counts of the writers.
	Replicas map[string]int
	// Rendered are the counts that the new manifest renders: what open restores.
	Rendered map[string]int
	// Names are the databases that exist, with their ALLOW_CONNECTIONS.
	Names map[string]bool
	// Allow is ALLOW_CONNECTIONS by database name.
	Allow map[string]bool
	// Sessions are sessions on an original: a proof fails while any is left.
	Sessions map[string]int
	// Maintenance is the maintenance setting of the main database name.
	Maintenance bool
	// Converted says that the database under the main name is the converted one.
	Converted bool
	// Fresh makes the mode "fresh".
	Fresh bool
	// OpenRuns is how many runs WaitRuns reports as left.
	OpenRuns int
	// Streams and CounterSubjects are what the purges clear.
	Streams         int
	CounterSubjects int
	// PanicAfterRenames makes DB.Swap panic after this many renames (a kill in
	// the middle of the swap). 0 is off.
	PanicAfterRenames int
	// FailAfterRenames makes DB.Swap return an error after this many renames.
	FailAfterRenames int
	renames          int
	// WatchEvery is how often the fake watcher proves the fence.
	WatchEvery time.Duration
	// OnCall runs at the start of a call, with the lock free. A test uses it to
	// panic at an exact point or to change the world.
	OnCall func(call string)
}

// NewWorld is an old deployment: five writers, two databases, no copy.
func NewWorld() *World {
	return &World{
		once: map[string]error{}, always: map[string]error{},
		Replicas: map[string]int{"main": 2, "scheduler": 1, "pgbouncer": 1, "worker": 3, "llm-gateway": 2, "web": 2},
		Rendered: map[string]int{"main": 2, "scheduler": 1, "pgbouncer": 1, "worker": 4, "llm-gateway": 2, "web": 2},
		Names:    map[string]bool{"app": true, "app_agentstate": true},
		Allow:    map[string]bool{"app": true, "app_agentstate": true},
		Sessions: map[string]int{}, Streams: 3, CounterSubjects: 2,
		WatchEvery: 5 * time.Millisecond,
	}
}

// Databases are the two databases of the world.
func Databases() []upgrade.Database {
	return []upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}, {Role: upgrade.RoleAgentState, Name: "app_agentstate"}}
}

// FailOnce makes the next call of that name fail.
func (w *World) FailOnce(call string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.once[call] = err
}

// FailAlways makes every call of that name fail.
func (w *World) FailAlways(call string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.always[call] = err
}

// Heal removes every failure.
func (w *World) Heal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.once, w.always = map[string]error{}, map[string]error{}
}

// SetConverted says, from a test, that the database under the main name is the
// converted one (another instance finished while this one waited).
func (w *World) SetConverted(v bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Converted = v
}

// Calls is every call so far, in order.
func (w *World) Calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

// Count is how many times a call was made.
func (w *World) Count(call string) int {
	n := 0
	for _, c := range w.Calls() {
		if c == call {
			n++
		}
	}
	return n
}

// Called says that a call was made.
func (w *World) Called(call string) bool { return w.Count(call) > 0 }

// Index is the position of the first call of that name, or -1.
func (w *World) Index(call string) int { return slices.Index(w.Calls(), call) }

// Reset forgets the calls, not the world.
func (w *World) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = nil
}

// call records a call and returns its injected failure.
func (w *World) call(name string) error {
	w.mu.Lock()
	hook := w.OnCall
	w.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, name)
	if err, ok := w.once[name]; ok {
		delete(w.once, name)
		return err
	}
	return w.always[name]
}

// With runs fn under the world's lock.
func (w *World) With(fn func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fn()
}

func saveCount(ctx context.Context, l upgrade.Ledger, name string, n int) error {
	_, err := l.SaveOnce(ctx, upgrade.ScopeRun, "replicas", name, []byte(strconv.Itoa(n)))
	return err
}

func (w *World) String() string {
	return fmt.Sprintf("replicas=%v names=%v allow=%v", w.Replicas, w.Names, w.Allow)
}
