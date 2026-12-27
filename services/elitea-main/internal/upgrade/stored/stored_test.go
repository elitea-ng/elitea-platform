package stored_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorguids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/stored"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

var base = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// tick moves the clock on by d.
func (c *clock) tick(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// world is what the fakes share: the order of events and the clock of the database.
type world struct {
	mu     sync.Mutex
	events []string
	// now is the time of the job; the database is skew ahead of it.
	now  *clock
	skew time.Duration
	// verified is what a pass writes as the start of its comparison: the time of
	// the job when the pass starts, plus the skew.
	verified time.Time
	passes   int
	objErr   error
	projects []guidnames.Project
}

func (w *world) log(e string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, e)
}

func (w *world) order() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.events...)
}

func (w *world) index(e string) int {
	for i, x := range w.order() {
		if x == e {
			return i
		}
	}
	return -1
}

type objects struct {
	w *world
	// before runs when a pass starts, with its number.
	before func(n int)
	// status overrides the answer of Status.
	status func(verified time.Time) guidnames.Status
}

func (o *objects) Projects(context.Context) ([]guidnames.Project, error) {
	o.w.log("projects")
	return o.w.projects, nil
}

func (o *objects) DBTime(context.Context) (time.Time, error) {
	return o.w.now.Now().Add(o.w.skew), nil
}

func (o *objects) Pass(_ context.Context, opts guidnames.PassOptions) error {
	o.w.now.tick(time.Second) // a pass takes time: it starts after the moment it was told to wait for
	o.w.mu.Lock()
	o.w.passes++
	n := o.w.passes
	o.w.verified = o.w.now.Now().Add(o.w.skew)
	err := o.w.objErr
	o.w.mu.Unlock()
	o.w.log("pass-" + string(rune('0'+n)))
	if o.before != nil {
		o.before(n)
	}
	if opts.ObjectWorkers != stored.ObjectWorkers || opts.ProjectWorkers != stored.ProjectWorkers {
		return errors.New("the pass does not run with the workers of the window")
	}
	if !opts.WritersStopped {
		// A resumed instance finds the marks of a killed one: it must settle them at once (the writers are fenced).
		return errors.New("the pass is not told that the writers are stopped, so it would wait out the grace of the marks of a killed instance")
	}
	return err
}

func (o *objects) Status(context.Context) (guidnames.Status, error) {
	o.w.mu.Lock()
	v := o.w.verified
	o.w.mu.Unlock()
	if o.status != nil {
		return o.status(v), nil
	}
	return guidnames.Status{Stores: []guidnames.StoreStatus{{Store: "s3:b/", Equal: true}}, Equal: true, VerifiedSince: &v}, nil
}

type vectors struct {
	w      *world
	opts   vectorguids.Options
	err    error
	status vectorguids.Status
}

func (v *vectors) Pass(_ context.Context, o vectorguids.Options) error {
	v.w.log("vectors")
	v.opts = o
	return v.err
}

func (v *vectors) Status(context.Context) (vectorguids.Status, error) {
	v.w.log("vectors-status")
	return v.status, nil
}

func newEnv(t *testing.T, w *world, fence func(context.Context) error) upgrade.Env {
	t.Helper()
	store := upgradetest.NewMemStore()
	sess, err := store.Acquire(context.Background(), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Release(context.Background()) })
	_, err = sess.Begin(context.Background(), "run1", upgradetest.Databases(), base)
	require.NoError(t, err)
	b := upgrade.DefaultBounds()
	b.ClockMargin = time.Minute
	return upgrade.Env{
		Run: sess.Run(), Ledger: sess, Log: slog.New(slog.DiscardHandler), Clock: w.now, Bounds: b,
		ProveFence: func(ctx context.Context) error {
			w.log("prove-fence")
			if fence != nil {
				return fence(ctx)
			}
			return nil
		},
	}
}

// runner makes a Runner over the fakes.
func runner(o *objects, v *vectors) *stored.Runner {
	r := &stored.Runner{Objects: o}
	if v != nil {
		r.Vectors = v
	}
	return r
}

func newWorld() *world {
	return &world{now: &clock{t: base.Add(time.Minute)}, projects: []guidnames.Project{{ID: 7, GUID: uuid.New()}, {ID: 8, GUID: uuid.New()}}}
}

func TestOnePassThatStartedAfterTheWritersStoppedIsTheProofAndNothingWaits(t *testing.T) {
	w := newWorld()
	o := &objects{w: w}
	env := newEnv(t, w, nil)
	stopped := base
	started := w.now.Now()
	require.NoError(t, runner(o, nil).Run(context.Background(), env, upgrade.StoredObjectsInput{LastWriterStopped: stopped}))

	require.Equal(t, 1, w.passes, "one pass: no last pass after a wait for the upload addresses")
	require.Less(t, w.index("pass-1"), w.index("prove-fence"), "the fence is proven before the proof is read: %v", w.order())
	require.False(t, w.verified.Before(stopped), "the pass started at %s", w.verified)
	require.Less(t, w.now.Now().Sub(started), time.Minute, "the clock did not move by a wait of 15 minutes")
}

func TestAPassThatStartedBeforeTheWritersStoppedIsNotAProof(t *testing.T) {
	w := newWorld()
	o := &objects{w: w, status: func(time.Time) guidnames.Status {
		v := base.Add(-time.Second)
		return guidnames.Status{Stores: []guidnames.StoreStatus{{Store: "s3:b/", Equal: true}}, Equal: true, VerifiedSince: &v}
	}}
	err := runner(o, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorContains(t, err, "not proven equal by a pass that started after")
}

func TestADatabaseClockThatIsAheadMovesTheMomentBack(t *testing.T) {
	w := newWorld()
	w.skew = 30 * time.Second // inside the margin: the database says base+30s when the job says base
	status := func(at time.Duration) func(time.Time) guidnames.Status {
		return func(time.Time) guidnames.Status {
			v := base.Add(at)
			return guidnames.Status{Stores: []guidnames.StoreStatus{{Store: "s3:b/", Equal: true}}, Equal: true, VerifiedSince: &v}
		}
	}
	err := runner(&objects{w: w, status: status(20 * time.Second)}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorContains(t, err, "not proven equal", "a comparison at base+20s of the database clock is before the stop at base+30s")
	require.NoError(t, runner(&objects{w: w, status: status(31 * time.Second)}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base}))
}

func TestAClockThatIsOffByMoreThanTheMarginStopsBeforeAnyPass(t *testing.T) {
	for _, skew := range []time.Duration{2 * time.Minute, -2 * time.Minute} {
		w := newWorld()
		w.skew = skew
		err := runner(&objects{w: w}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
		require.ErrorContains(t, err, "clock of the database differs")
		require.Zero(t, w.passes)
	}
}

func TestAFenceThatIsNotProvenStopsTheProof(t *testing.T) {
	w := newWorld()
	o := &objects{w: w}
	env := newEnv(t, w, func(context.Context) error { return upgrade.ErrFenceBroken })
	err := runner(o, nil).Run(context.Background(), env, upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorIs(t, err, upgrade.ErrFenceBroken)
	require.Equal(t, 1, w.passes, "the pass ran, and the proof was not read")
}

func TestThePrefixesAreSavedBeforeTheFirstCopyAndAnotherGUIDIsKept(t *testing.T) {
	w := newWorld()
	env := newEnv(t, w, nil)
	var seen int
	o := &objects{w: w, before: func(n int) {
		if n == 1 {
			saved, err := env.Ledger.Saved(context.Background(), upgrade.ScopeStable, stored.PrefixKind)
			require.NoError(t, err)
			seen = len(saved)
		}
	}}
	require.NoError(t, runner(o, nil).Run(context.Background(), env, upgrade.StoredObjectsInput{LastWriterStopped: base}))
	require.Equal(t, 2, seen, "both projects were recorded before the first pass")

	// A second attempt: project 7 has another GUID. The first one stays recorded.
	first := w.projects[0].GUID
	w.projects[0].GUID = uuid.New()
	w.passes = 0
	require.NoError(t, runner(o, nil).Run(context.Background(), env, upgrade.StoredObjectsInput{LastWriterStopped: base}))
	saved, err := env.Ledger.Saved(context.Background(), upgrade.ScopeStable, stored.PrefixKind)
	require.NoError(t, err)
	require.Len(t, saved, 3)
	require.Contains(t, saved, "7|"+first.String())
	require.Contains(t, saved, "7|"+w.projects[0].GUID.String())
}

func TestTheVectorPassRunsWithTheWindowOptionsAndIsProved(t *testing.T) {
	w := newWorld()
	v := &vectors{w: w}
	err := runner(&objects{w: w}, v).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorContains(t, err, "not complete", "a status that is not complete is refused")
	require.True(t, v.opts.Fast)
	require.Equal(t, base, v.opts.Since)

	v.status = vectorguids.Status{Equal: true, VerifiedSince: ptr(base.Add(time.Hour))}
	require.NoError(t, runner(&objects{w: w}, v).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base}))
}

func TestAComparisonThatStartedBeforeTheWritersStoppedIsNotAProof(t *testing.T) {
	w := newWorld()
	v := &vectors{w: w, status: vectorguids.Status{Equal: true, VerifiedSince: ptr(base.Add(-time.Minute))}}
	err := runner(&objects{w: w}, v).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorContains(t, err, "not complete")
}

func TestADeploymentWithoutAnObjectStoreCopiesNothing(t *testing.T) {
	w := newWorld()
	r := runner(&objects{w: w}, nil)
	r.NoObjectStore = true
	require.NoError(t, r.Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base}))
	require.Equal(t, 0, w.passes, "no object pass runs")
	require.Equal(t, -1, w.index("prove-fence"), "and no proof that needs the fence")
}

func TestADeploymentWithoutAVectorStoreSkipsThePass(t *testing.T) {
	w := newWorld()
	require.NoError(t, runner(&objects{w: w}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base}))
	require.Equal(t, -1, w.index("vectors"))
}

func TestWhatNoRuleCanSettleIsARefusal(t *testing.T) {
	w := newWorld()
	w.objErr = guidnames.ErrNameTooLong
	err := runner(&objects{w: w}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorIs(t, err, upgrade.ErrRefused)

	w = newWorld()
	v := &vectors{w: w, err: vectorguids.ErrConflict}
	err = runner(&objects{w: w}, v).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.ErrorIs(t, err, upgrade.ErrRefused)

	w = newWorld()
	w.objErr = errors.New("the store is down")
	err = runner(&objects{w: w}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.Error(t, err)
	require.NotErrorIs(t, err, upgrade.ErrRefused, "a failure that a retry may cure is not a refusal")
}

func TestTheMomentTheLastWriterStoppedIsRequired(t *testing.T) {
	w := newWorld()
	err := runner(&objects{w: w}, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{})
	require.ErrorContains(t, err, "last writer stopped")
	require.Zero(t, w.passes)
}

func TestTheProofNamesTheStoreThatIsNotEqual(t *testing.T) {
	w := newWorld()
	o := &objects{w: w, status: func(v time.Time) guidnames.Status {
		return guidnames.Status{Stores: []guidnames.StoreStatus{{
			Store: "s3:bucket/", Projects: 4, EqualProjects: 3, Pending: 2, Failed: 1,
			Errors: []guidnames.ProjectError{{ProjectID: 8, Error: "list objects: timeout"}},
		}}}
	}}
	err := runner(o, nil).Run(context.Background(), newEnv(t, w, nil), upgrade.StoredObjectsInput{LastWriterStopped: base})
	require.Error(t, err)
	msg := err.Error()
	for _, want := range []string{"s3:bucket/", "3 of 4 projects", "2 objects pending", "project 8: list objects: timeout"} {
		require.True(t, strings.Contains(msg, want), "%q is not in %q", want, msg)
	}
}

func ptr[T any](v T) *T { return &v }
