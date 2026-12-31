package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// This file is the part of the fence that is the same on every platform. What
// is different (the Kubernetes API, the container socket, the process table of
// the native script) sits behind the platform interface in fence_k8s.go,
// fence_engine.go and fence_process.go.
//
// The rules (design sections 5 and 9):
//
//   - Record, then act. Record saves what every writer is now, before the first
//     stop, and never replaces a saved value with a live read (Ledger.SaveOnce).
//   - Wave one stops every writer except the ones that main needs for the
//     settle step: elitea-main, the scheduler and the pooler. Wave two stops
//     the rest.
//   - A stop is proven. No writer may exist, and a writer that is only
//     terminating counts as a writer.
//   - Nothing is restored by a live read. Restore puts back what Record saved.

// KindWriter is the Ledger kind under which the fence saves its items.
const KindWriter = "writer"

// Item is one workload that the fence can stop: a Deployment, a CronJob, a
// ScaledObject or a running Job on Kubernetes; a container on a compose
// project; a process of the native script.
type Item struct {
	// Key names the item in the ledger. It never changes for one workload.
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	Wave Wave   `json:"wave"`
	// State is what Record saves and Restore puts back. Its shape belongs to the
	// platform.
	State json.RawMessage `json:"state,omitempty"`
}

// Alive is something that proves the fence wrong: a pod, a container or a
// process that runs, is starting or is terminating.
type Alive struct {
	What string
	Wave Wave
}

// platform is what a fence needs from the place it runs on.
type platform interface {
	// name is "kubernetes", "engine" or "process", for messages.
	name() string
	// probe tests every right the fence needs. It changes nothing that matters.
	probe(ctx context.Context, env Env) error
	// list gives every writer that exists now, with the state to save.
	list(ctx context.Context) ([]Item, error)
	// stop asks one item to stop. It is idempotent.
	stop(ctx context.Context, it Item) error
	// alive gives everything that runs, starts or terminates now.
	alive(ctx context.Context) ([]Alive, error)
	// restore puts one saved item back. It is idempotent.
	restore(ctx context.Context, it Item) error
	// open is the post step: the writers back to what the new manifest wants.
	// saved is what Record saved.
	open(ctx context.Context, env Env, saved []Item) error
	// ready checks the writers once: every one that should run does.
	ready(ctx context.Context, env Env, saved []Item) error
}

// pollEvery is how often a stop looks again.
const defaultPoll = time.Second

// fence implements Fence and Opener on any platform.
type fence struct {
	p    platform
	poll time.Duration
	// after is the sleep between polls. Tests replace it.
	sleep func(context.Context, time.Duration) error
	// transientLimit is how many proof errors in a row the watcher tolerates
	// before it raises the alarm. A writer that is found raises it at once.
	transientLimit int
}

func newFence(p platform) *fence {
	return &fence{p: p, poll: defaultPoll, sleep: sleepCtx, transientLimit: 3}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-t.C:
		return nil
	}
}

// Probe is A1b.
func (f *fence) Probe(ctx context.Context, env Env) error {
	if err := f.p.probe(ctx, env); err != nil {
		return fmt.Errorf("the fence cannot work on %s: %w", f.p.name(), err)
	}
	return nil
}

// Record saves every writer. It acts on nothing.
func (f *fence) Record(ctx context.Context, env Env) error {
	_, err := f.known(ctx, env)
	return err
}

// known is the saved items plus the writers that exist now and are not saved
// yet. The live ones are saved first, so the saved value of an item is always
// the first one.
func (f *fence) known(ctx context.Context, env Env) ([]Item, error) {
	live, err := f.p.list(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the writers: %w", err)
	}
	for _, it := range live {
		raw, err := json.Marshal(it)
		if err != nil {
			return nil, err
		}
		if _, err := env.Ledger.SaveOnce(ctx, ScopeRun, KindWriter, it.Key, raw); err != nil {
			return nil, fmt.Errorf("save %s: %w", it.Key, err)
		}
	}
	return f.saved(ctx, env)
}

// saved reads the saved items, in a fixed order.
func (f *fence) saved(ctx context.Context, env Env) ([]Item, error) {
	m, err := env.Ledger.Saved(ctx, ScopeRun, KindWriter)
	if err != nil {
		return nil, fmt.Errorf("read the saved writers: %w", err)
	}
	items := make([]Item, 0, len(m))
	for key, raw := range m {
		var it Item
		if err := json.Unmarshal(raw, &it); err != nil {
			return nil, fmt.Errorf("the saved writer %s is damaged: %w", key, err)
		}
		it.Key = key
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return stopOrder(items[i]) < stopOrder(items[j]) })
	return items, nil
}

// Kinds of Item on Kubernetes. The order of stopOrder is the order of a stop:
// the autoscaler goes first, because it would bring the Deployment back.
const (
	kindScaledObject = "scaledobject"
	kindCronJob      = "cronjob"
	kindJob          = "job"
	kindDeployment   = "deployment"
	kindContainer    = "container"
	kindProcess      = "process"
)

func stopOrder(it Item) string {
	rank := map[string]string{kindScaledObject: "0", kindCronJob: "1", kindJob: "2", kindDeployment: "3", kindContainer: "3", kindProcess: "3"}[it.Kind]
	return rank + "/" + it.Key
}

// Stop stops the writers of the wave and returns when they are proven gone.
func (f *fence) Stop(ctx context.Context, env Env, wave Wave) error {
	items, err := f.known(ctx, env)
	if err != nil {
		return err
	}
	var mine []Item
	for _, it := range items {
		if it.Wave == wave {
			mine = append(mine, it)
		}
	}
	env.Log.InfoContext(ctx, "the fence stops writers", "wave", int(wave), "platform", f.p.name(), "items", len(mine))
	if err := f.stopAll(ctx, mine); err != nil {
		return err
	}
	return f.waitGone(ctx, env, mine, wave)
}

func (f *fence) stopAll(ctx context.Context, items []Item) error {
	var errs []error
	for _, it := range items {
		if err := f.p.stop(ctx, it); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", it.Key, err))
		}
	}
	return errors.Join(errs...)
}

// Restore puts back what Record saved: every item, whatever its wave. Items
// that cannot be put back are all tried, then the errors are joined, so the
// next try starts from where this one failed.
func (f *fence) Restore(ctx context.Context, env Env) error {
	items, err := f.saved(ctx, env)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	// Workloads first, the autoscaler and the schedules after them: an
	// autoscaler that is unpaused before its target exists would act on nothing,
	// and a schedule must not start a Job before the servers it feeds.
	slices.SortStableFunc(items, func(a, b Item) int { return restoreRank(a) - restoreRank(b) })
	var errs []error
	for _, it := range items {
		if it.Kind == kindJob {
			// Said once per Job, here, because the platform cannot undo a delete.
			env.Log.WarnContext(ctx, "a Job that was running was deleted by the stop and cannot come back; whatever started it must start it again", "job", it.Name)
		}
		if err := f.p.restore(ctx, it); err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", it.Key, err))
		}
	}
	if len(errs) == 0 {
		env.Log.InfoContext(ctx, "the writers are back as they were", "platform", f.p.name(), "items", len(items))
	}
	return errors.Join(errs...)
}

func restoreRank(it Item) int {
	switch it.Kind {
	case kindDeployment, kindContainer, kindProcess:
		return 0
	case kindScaledObject:
		return 1
	default:
		return 2
	}
}

// Open is the post step on this platform.
func (f *fence) Open(ctx context.Context, env Env) error {
	saved, err := f.saved(ctx, env)
	if err != nil {
		return err
	}
	return f.p.open(ctx, env, saved)
}

// starter is what a platform adds when it has a start step (Kubernetes): the
// servers of one wave, in the order of the sync.
type starter interface {
	start(ctx context.Context, env Env, saved []Item, wave int) error
}

// versionChecker is what a platform adds when it can tell an old server from a
// new one before it starts anything.
type versionChecker interface {
	CheckVersions(ctx context.Context, env Env, saved []Item) error
}

// Start brings up the servers of one wave (see Starter). A platform that has no
// start step does nothing: the open step starts everything there.
func (f *fence) Start(ctx context.Context, env Env, wave int) error {
	saved, err := f.saved(ctx, env)
	if err != nil {
		return err
	}
	s, ok := f.p.(starter)
	if !ok {
		env.Log.InfoContext(ctx, "this platform has no start step; the open step starts the servers", "platform", f.p.name())
		return nil
	}
	return s.start(ctx, env, saved, wave)
}

// CheckVersions refuses while a server that is to start is still the old version.
func (f *fence) CheckVersions(ctx context.Context, env Env) error {
	v, ok := f.p.(versionChecker)
	if !ok {
		return nil
	}
	saved, err := f.saved(ctx, env)
	if err != nil {
		return err
	}
	return v.CheckVersions(ctx, env, saved)
}

// Health is the light check of the writers: they run, and they are ready.
func (f *fence) Health(ctx context.Context, env Env) error {
	saved, err := f.saved(ctx, env)
	if err != nil {
		return err
	}
	return f.p.ready(ctx, env, saved)
}

// waveSet is the names of the workloads that stop in wave two.
type waveSet map[string]bool

// parseWaveSet reads a comma list; an empty list gives the defaults.
func parseWaveSet(list string, defaults ...string) waveSet {
	out := waveSet{}
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	if len(out) == 0 {
		for _, n := range defaults {
			out[n] = true
		}
	}
	return out
}

// wave is WaveTwo for a name in the set, and WaveOne for the rest. A name is
// tried as it is, with the release prefix of a generated name taken away.
func (w waveSet) wave(names ...string) Wave {
	for _, n := range names {
		if n != "" && w[n] {
			return WaveTwo
		}
	}
	return WaveOne
}

// lazyPlatform makes the real platform on first use. A constructor does no I/O
// and demands no setting, because a fresh install and a converted database use
// no fence at all: the token, the socket or the state directory may not exist
// there.
type lazyPlatform struct {
	label string
	make  func() (platform, error)

	once sync.Once
	p    platform
	err  error
}

func (l *lazyPlatform) get() (platform, error) {
	l.once.Do(func() { l.p, l.err = l.make() })
	return l.p, l.err
}

func (l *lazyPlatform) name() string { return l.label }

func (l *lazyPlatform) probe(ctx context.Context, env Env) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	return p.probe(ctx, env)
}

func (l *lazyPlatform) list(ctx context.Context) ([]Item, error) {
	p, err := l.get()
	if err != nil {
		return nil, err
	}
	return p.list(ctx)
}

func (l *lazyPlatform) stop(ctx context.Context, it Item) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	return p.stop(ctx, it)
}

func (l *lazyPlatform) alive(ctx context.Context) ([]Alive, error) {
	p, err := l.get()
	if err != nil {
		return nil, err
	}
	return p.alive(ctx)
}

func (l *lazyPlatform) restore(ctx context.Context, it Item) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	return p.restore(ctx, it)
}

func (l *lazyPlatform) open(ctx context.Context, env Env, saved []Item) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	return p.open(ctx, env, saved)
}

func (l *lazyPlatform) ready(ctx context.Context, env Env, saved []Item) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	return p.ready(ctx, env, saved)
}

func (l *lazyPlatform) start(ctx context.Context, env Env, saved []Item, wave int) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	if s, ok := p.(starter); ok {
		return s.start(ctx, env, saved, wave)
	}
	return nil
}

func (l *lazyPlatform) CheckVersions(ctx context.Context, env Env, saved []Item) error {
	p, err := l.get()
	if err != nil {
		return err
	}
	if v, ok := p.(versionChecker); ok {
		return v.CheckVersions(ctx, env, saved)
	}
	return nil
}

// NewKubeFenceFromEnv is NewKubeFence with the in-cluster settings read on
// first use.
func NewKubeFenceFromEnv(lookup func(string) (string, bool)) (Fence, Opener) {
	return newLazy("kubernetes", func() (platform, error) {
		cfg, err := KubeConfigFromEnv(lookup)
		if err != nil {
			return nil, err
		}
		return newKubePlatform(cfg), nil
	})
}

func newLazy(label string, make func() (platform, error)) (Fence, Opener) {
	f := newFence(&lazyPlatform{label: label, make: make})
	return f, f
}
