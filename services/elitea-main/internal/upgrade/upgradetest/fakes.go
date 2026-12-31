package upgradetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// Survived says that the writers that stay in wave one are not stopped by it.
var waveOneKeeps = map[string]bool{"main": true, "scheduler": true, "pgbouncer": true}

/* ── fence ─────────────────────────────────────────────────────────────── */

// FakeFence stops writers in the world. Record saves the live counts once.
type FakeFence struct{ W *World }

func (f FakeFence) Probe(context.Context, upgrade.Env) error { return f.W.call("Fence.Probe") }

func (f FakeFence) Record(ctx context.Context, env upgrade.Env) error {
	if err := f.W.call("Fence.Record"); err != nil {
		return err
	}
	f.W.mu.Lock()
	live := map[string]int{}
	for k, v := range f.W.Replicas {
		live[k] = v
	}
	f.W.mu.Unlock()
	for name, n := range live {
		// SaveOnce keeps the first value: a live read after a crash cannot replace it.
		if err := saveCount(ctx, env.Ledger, name, n); err != nil {
			return err
		}
	}
	return nil
}

func (f FakeFence) Stop(_ context.Context, _ upgrade.Env, wave upgrade.Wave) error {
	if err := f.W.call("Fence.Stop:" + strconv.Itoa(int(wave))); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for name := range f.W.Replicas {
		if wave == upgrade.WaveOne && waveOneKeeps[name] {
			continue
		}
		f.W.Replicas[name] = 0
	}
	return nil
}

func (f FakeFence) Prove(context.Context, upgrade.Env) error {
	if err := f.W.call("Fence.Prove"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for name, n := range f.W.Replicas {
		if n > 0 {
			return fmt.Errorf("writer %s runs with %d replicas", name, n)
		}
	}
	return nil
}

func (f FakeFence) Watch(ctx context.Context, env upgrade.Env, extra upgrade.ProofFunc, alarm func(error)) func() {
	_ = f.W.call("Fence.Watch")
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(f.W.WatchEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				err := f.proveQuiet()
				if err == nil && extra != nil {
					err = extra(ctx)
				}
				if err != nil {
					alarm(err)
					return
				}
			}
		}
	}()
	var once = make(chan struct{}, 1)
	return func() {
		select {
		case once <- struct{}{}:
			close(done)
			<-stopped
			_ = f.W.call("Fence.WatchStopped")
		default:
		}
	}
}

// proveQuiet is Prove without the call log: the watcher must not fill it.
func (f FakeFence) proveQuiet() error {
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for name, n := range f.W.Replicas {
		if n > 0 {
			return fmt.Errorf("writer %s runs with %d replicas", name, n)
		}
	}
	return nil
}

func (f FakeFence) Restore(ctx context.Context, env upgrade.Env) error {
	if err := f.W.call("Fence.Restore"); err != nil {
		return err
	}
	saved, err := env.Ledger.Saved(ctx, upgrade.ScopeRun, "replicas")
	if err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for name, raw := range saved {
		n, _ := strconv.Atoi(string(raw))
		f.W.Replicas[name] = n
	}
	return nil
}

/* ── databases ─────────────────────────────────────────────────────────── */

// FakeDB keeps database names in the world. Its swap follows upgrade.PlanSwap,
// so the half-rename rules are in every orchestrator test.
type FakeDB struct{ W *World }

func (f FakeDB) Probe(context.Context, upgrade.Env) error { return f.W.call("DB.Probe") }

func (f FakeDB) Guard(_ context.Context, env upgrade.Env) error {
	if err := f.W.call("DB.Guard"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for _, d := range env.Run.Databases {
		f.W.Allow[d.Name] = false
		f.W.Sessions[d.Name] = 0
	}
	return nil
}

func (f FakeDB) ProveGuard(_ context.Context, env upgrade.Env) error {
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for _, d := range env.Run.Databases {
		if f.W.Allow[d.Name] {
			return fmt.Errorf("%w: database %s accepts connections", upgrade.ErrGuardBroken, d.Name)
		}
		if f.W.Sessions[d.Name] > 0 {
			return fmt.Errorf("%w: database %s has %d sessions", upgrade.ErrGuardBroken, d.Name, f.W.Sessions[d.Name])
		}
	}
	return nil
}

func (f FakeDB) Copy(_ context.Context, env upgrade.Env) error {
	if err := f.W.call("DB.Copy"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for _, d := range env.Run.Databases {
		f.W.Names[d.CopyName()] = true
		f.W.Allow[d.CopyName()] = true
	}
	return nil
}

func (f FakeDB) names(d upgrade.Database) upgrade.Names {
	return upgrade.Names{Original: f.W.Names[d.Name], Pre: f.W.Names[d.PreName()], Copy: f.W.Names[d.CopyName()]}
}

func (f FakeDB) Swap(_ context.Context, env upgrade.Env) error {
	if err := f.W.call("DB.Swap"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	if env.Run.Intent == nil {
		return errors.New("swap without a recorded intent")
	}
	byName := map[string]upgrade.Database{}
	for _, d := range env.Run.Databases {
		byName[d.Name] = d
	}
	for _, name := range env.Run.Intent.Order {
		d := byName[name]
		plan, err := upgrade.PlanSwap(d, f.names(d), true, !env.Run.Swapped.IsZero())
		if err != nil {
			return err
		}
		for _, r := range plan.Renames {
			f.W.Names[r.From], f.W.Names[r.To] = false, true
			f.W.Allow[r.To], f.W.Allow[r.From] = f.W.Allow[r.From], false
			f.W.renames++
			if f.W.PanicAfterRenames > 0 && f.W.renames == f.W.PanicAfterRenames {
				panic("kill in the swap")
			}
			if f.W.FailAfterRenames > 0 && f.W.renames == f.W.FailAfterRenames {
				return errors.New("the swap failed half way")
			}
		}
		if d.Role == upgrade.RoleMain && plan.Action == upgrade.SwapRename {
			f.W.Allow[d.Name] = true // the new database is opened as the last act
			f.W.Converted = true
		}
	}
	return nil
}

func (f FakeDB) SwapState(_ context.Context, env upgrade.Env) (upgrade.SwapState, error) {
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	var states []upgrade.SwapState
	for _, d := range env.Run.Databases {
		plan, err := upgrade.PlanSwap(d, f.names(d), env.Run.Intent != nil, false)
		if err != nil {
			return 0, err
		}
		states = append(states, plan.State)
	}
	// The same fold as the real copier: a swap that is done for one database and
	// not for another is partial, never done.
	return upgrade.FoldSwapStates(states), nil
}

func (f FakeDB) Allow(_ context.Context, env upgrade.Env) error {
	if err := f.W.call("DB.Allow"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for _, d := range env.Run.Databases {
		f.W.Allow[d.Name] = true
	}
	return nil
}

func (f FakeDB) DropCopies(_ context.Context, env upgrade.Env) error {
	if err := f.W.call("DB.DropCopies"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for _, d := range env.Run.Databases {
		delete(f.W.Names, d.CopyName())
		delete(f.W.Allow, d.CopyName())
	}
	return nil
}

/* ── drain ─────────────────────────────────────────────────────────────── */

// FakeDrain keeps the maintenance setting in the world.
type FakeDrain struct{ W *World }

func (f FakeDrain) EnterMaintenance(ctx context.Context, env upgrade.Env) error {
	if err := f.W.call("Drain.EnterMaintenance"); err != nil {
		return err
	}
	f.W.mu.Lock()
	old := f.W.Maintenance
	f.W.mu.Unlock()
	if _, err := env.Ledger.SaveOnce(ctx, upgrade.ScopeRun, "maintenance", "old", []byte(strconv.FormatBool(old))); err != nil {
		return err
	}
	f.W.With(func() { f.W.Maintenance = true })
	return nil
}

func (f FakeDrain) WaitRuns(_ context.Context, _ upgrade.Env, _ time.Duration) (int, error) {
	if err := f.W.call("Drain.WaitRuns"); err != nil {
		return 0, err
	}
	return f.W.OpenRuns, nil
}

func (f FakeDrain) Settle(context.Context, upgrade.Env, upgrade.DrainBounds) error {
	return f.W.call("Drain.Settle")
}

func (f FakeDrain) LeaveMaintenance(ctx context.Context, env upgrade.Env) error {
	if err := f.W.call("Drain.LeaveMaintenance"); err != nil {
		return err
	}
	saved, err := env.Ledger.Saved(ctx, upgrade.ScopeRun, "maintenance")
	if err != nil {
		return err
	}
	if raw, ok := saved["old"]; ok {
		v, _ := strconv.ParseBool(string(raw))
		f.W.With(func() { f.W.Maintenance = v })
	}
	return nil
}

func (f FakeDrain) PurgeStreams(context.Context, upgrade.Env) error {
	if err := f.W.call("Drain.PurgeStreams"); err != nil {
		return err
	}
	f.W.With(func() { f.W.Streams = 0 })
	return nil
}

func (f FakeDrain) PurgeCounters(context.Context, upgrade.Env) error {
	if err := f.W.call("Drain.PurgeCounters"); err != nil {
		return err
	}
	f.W.With(func() { f.W.CounterSubjects = 0 })
	return nil
}

/* ── conversion and the rest ───────────────────────────────────────────── */

func placeName(p upgrade.Place) string {
	if p == upgrade.InPlace {
		return "inplace"
	}
	return "copy"
}

// FakeConverter logs its calls.
type FakeConverter struct{ W *World }

func (f FakeConverter) Migrate(_ context.Context, _ upgrade.Env, p upgrade.Place) error {
	return f.W.call("Converter.Migrate:" + placeName(p))
}

func (f FakeConverter) Prepare(_ context.Context, _ upgrade.Env, p upgrade.Place) error {
	return f.W.call("Converter.Prepare:" + placeName(p))
}

func (f FakeConverter) Convert(ctx context.Context, _ upgrade.Env, p upgrade.Place) error {
	if err := f.W.call("Converter.Convert:" + placeName(p)); err != nil {
		return err
	}
	return ctx.Err() // a stop ends the real conversion with an error
}

func (f FakeConverter) Verify(context.Context, upgrade.Env) error {
	return f.W.call("Converter.Verify")
}

// FakeStored logs its call and the time it was told.
type FakeStored struct {
	W    *World
	Seen *upgrade.StoredObjectsInput
}

func (f FakeStored) Run(_ context.Context, _ upgrade.Env, in upgrade.StoredObjectsInput) error {
	if f.Seen != nil {
		*f.Seen = in
	}
	return f.W.call("Stored.Run")
}

// FakeSettings logs its call.
type FakeSettings struct{ W *World }

func (f FakeSettings) Translate(context.Context, upgrade.Env) error {
	return f.W.call("Settings.Translate")
}

// FakeCheck logs its call.
type FakeCheck struct{ W *World }

func (f FakeCheck) Run(context.Context, upgrade.Env) error { return f.W.call("Check.Run") }

// FakeOpener restores the replica counts that the new manifest renders.
type FakeOpener struct{ W *World }

func (f FakeOpener) Open(context.Context, upgrade.Env) error {
	if err := f.W.call("Opener.Open"); err != nil {
		return err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	for name, n := range f.W.Rendered {
		f.W.Replicas[name] = n
	}
	return nil
}

// Start is the start step of one wave. The fake brings up nothing: the world's
// replica counts change only at Open.
func (f FakeOpener) Start(_ context.Context, _ upgrade.Env, wave int) error {
	return f.W.call(fmt.Sprintf("Opener.Start.%d", wave))
}

func (f FakeOpener) Health(context.Context, upgrade.Env) error { return f.W.call("Opener.Health") }

// FakeSurveyor answers a small deployment.
type FakeSurveyor struct{ W *World }

func (f FakeSurveyor) CheckInputs(context.Context, upgrade.Env) error {
	return f.W.call("Surveyor.CheckInputs")
}

func (f FakeSurveyor) Survey(context.Context, upgrade.Env) (upgrade.Survey, error) {
	if err := f.W.call("Surveyor.Survey"); err != nil {
		return upgrade.Survey{}, err
	}
	return upgrade.Survey{
		LedgerHead: 400, DatabaseBytes: map[string]int64{"app": 2 << 30, "app_agentstate": 100 << 20},
		Projects: 40, LargestUnits: []int64{300 << 20, 200 << 20}, Objects: 120000, Points: 3_000_000,
	}, nil
}

// FakeMode reads the kind of database from the world.
type FakeMode struct{ W *World }

func (f FakeMode) Detect(context.Context) (upgrade.Mode, error) {
	if err := f.W.call("Mode.Detect"); err != nil {
		return "", err
	}
	f.W.mu.Lock()
	defer f.W.mu.Unlock()
	switch {
	case !f.W.Names["app"]:
		return upgrade.ModeMissing, nil
	case f.W.Fresh:
		return upgrade.ModeFresh, nil
	case f.W.Converted:
		return upgrade.ModeConverted, nil
	}
	return upgrade.ModeLegacy, nil
}

// Cleaner and exporter fakes for the commands that use them.
type FakeCleaner struct{ W *World }

func (f FakeCleaner) Cleanup(context.Context, upgrade.Env) error { return f.W.call("Cleaner.Cleanup") }

// FakeExporter writes one line.
type FakeExporter struct{ W *World }

func (f FakeExporter) Export(_ context.Context, w io.Writer) error {
	if err := f.W.call("Exporter.Export"); err != nil {
		return err
	}
	_, err := io.WriteString(w, "kind,old,guid\n")
	return err
}

// Deps wires every fake of the world into upgrade.Deps, with a store.
func Deps(w *World, store upgrade.StateStore) upgrade.Deps {
	b := upgrade.DefaultBounds()
	b.Heartbeat = 0 // tests that want a heartbeat set it
	b.Window = time.Hour
	return upgrade.Deps{
		Store: store, Mode: FakeMode{w}, Surveyor: FakeSurveyor{w}, Fence: FakeFence{w}, DB: FakeDB{w},
		Drain: FakeDrain{w}, Converter: FakeConverter{w}, Stored: FakeStored{W: w}, Settings: FakeSettings{w},
		Check: FakeCheck{w}, Opener: FakeOpener{w}, Databases: Databases(), Bounds: b,
		NewRunID: func() string { return "0123456789ab" },
	}
}

// Clock is a settable time.
type Clock struct {
	mu sync.Mutex
	T  time.Time
}

// NewClock starts at a fixed time.
func NewClock() *Clock { return &Clock{T: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)} }

// Now is the time of the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.T
}

// Advance moves the clock.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.T = c.T.Add(d)
}
