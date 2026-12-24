package vectorguids

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

// watched wraps the store and reports which projects have a write in flight.
type watched struct {
	*store
	mu       sync.Mutex
	inflight map[int64]int
	peak     int
	both     chan struct{}
	once     sync.Once
	bothSeen bool
	hold     time.Duration
}

func newWatched(s *store, hold time.Duration) *watched {
	return &watched{store: s, inflight: map[int64]int{}, both: make(chan struct{}), hold: hold}
}

func (v *watched) StampGuidKeys(ctx context.Context, in *vectorv1.StampGuidKeysRequest, opts ...grpc.CallOption) (*vectorv1.StampGuidKeysResponse, error) {
	if in.GetCheckOnly() {
		return v.store.StampGuidKeys(ctx, in, opts...)
	}
	v.mu.Lock()
	v.inflight[wireNumber(in.GetProjectId())]++
	running := 0
	for _, n := range v.inflight {
		running += n
	}
	v.peak = max(v.peak, running)
	if v.inflight[7] > 0 && v.inflight[8] > 0 {
		v.bothSeen = true
		v.once.Do(func() { close(v.both) })
	}
	v.mu.Unlock()
	select {
	case <-v.both:
	case <-time.After(v.hold):
	}
	defer func() {
		v.mu.Lock()
		v.inflight[wireNumber(in.GetProjectId())]--
		v.mu.Unlock()
	}()
	return v.store.StampGuidKeys(ctx, in, opts...)
}

func (w *world) with(vectors Vectors) {
	w.job = New(w.pool, vectors, slog.New(slog.DiscardHandler))
	w.job.batch = 2
	w.job.wait = time.Millisecond
}

// The window of the upgrade stamps projects side by side.
func TestProjectsAreStampedSideBySideInTheWindow(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	v := newWatched(w.store, 400*time.Millisecond)
	w.with(v)

	require.NoError(t, w.job.PassWith(context.Background(), Options{Fast: true, Workers: 2}))

	require.True(t, v.bothSeen, "the two projects were never stamped at the same time")
	require.True(t, w.status(t).Equal)
	for _, p := range w.store.points {
		require.Equal(t, w.guid[p.project], p.projectGUID)
	}
}

func TestTheWindowOptionsGiveEightProjectsAtATimeAndTheLowPause(t *testing.T) {
	w := newWorld(t)
	run := w.job.newRun(Options{Fast: true})
	require.Equal(t, fastWorkers, run.workers)
	require.Equal(t, time.Millisecond, run.wait, "the pause only goes down: the test job has 1 ms")
	require.Equal(t, 1, w.job.newRun(Options{}).workers, "the routine stamps one project at a time")
	require.Equal(t, 3, w.job.newRun(Options{Workers: 3}).workers)

	job := New(w.pool, w.store, nil)
	require.Equal(t, fastPause, job.newRun(Options{Fast: true}).wait)
	require.Equal(t, pause, job.newRun(Options{}).wait)
}

func TestOneProjectAtATimeIsTheDefault(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	v := newWatched(w.store, 30*time.Millisecond)
	w.with(v)
	require.NoError(t, w.job.Pass(context.Background()))
	require.False(t, v.bothSeen)
	require.Equal(t, 1, v.peak)
}

// A second attempt works on a new copy of the database: the toolkits and agents
// have other GUIDs, the projects keep theirs. The points of the first attempt are
// written again, not skipped.
func TestASecondAttemptOverwritesTheOwnerKeysOfTheFirst(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	ctx := context.Background()
	require.NoError(t, w.job.Pass(ctx))
	firstToolkit := w.toolkit[[2]int64{7, 11}]

	for row := range w.toolkit {
		w.toolkit[row] = uuid.NewString()
		_, err := w.pool.Exec(ctx, `UPDATE p_`+string('0'+rune(row[0]))+`.elitea_tools SET uuid = $1 WHERE id = $2`, w.toolkit[row], row[1])
		require.NoError(t, err)
	}
	for row := range w.agent {
		w.agent[row] = uuid.NewString()
		_, err := w.pool.Exec(ctx, `UPDATE p_`+string('0'+rune(row[0]))+`.applications SET uuid = $1 WHERE id = $2`, w.agent[row], row[1])
		require.NoError(t, err)
	}
	require.NotEqual(t, firstToolkit, w.toolkit[[2]int64{7, 11}])

	// The window asks for a comparison that started after the last writer stopped.
	require.NoError(t, w.job.PassWith(ctx, Options{Since: time.Now(), Fast: true}))

	require.True(t, w.status(t).Equal)
	for _, p := range w.store.points {
		require.Equal(t, w.guid[p.project], p.projectGUID)
		switch p.source {
		case sourceIndex, sourceMemory:
			require.Equal(t, w.toolkit[[2]int64{p.project, 11}], p.ownerGUID, "%+v still holds the key of the first attempt", p)
		case sourceInventory:
			require.Equal(t, w.toolkit[[2]int64{p.project, map[int64]int64{7: 12, 8: 11}[p.project]}], p.ownerGUID, "%+v", p)
		case sourceAgent:
			require.Equal(t, w.agent[[2]int64{p.project, 21}], p.ownerGUID, "%+v", p)
		}
	}
}

// Points that hold the GUID of another project need a person: the pass does not
// overwrite them, and the error says what it is.
func TestAProjectGUIDThatChangedBetweenAttemptsIsAConflictAndNotOverwritten(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	ctx := context.Background()
	require.NoError(t, w.job.Pass(ctx))
	firstGUID := w.guid[7]
	_, err := w.pool.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = 7`, uuid.NewString())
	require.NoError(t, err)

	err = w.job.PassWith(ctx, Options{Since: time.Now(), Fast: true})

	require.ErrorIs(t, err, ErrConflict)
	for _, p := range w.store.points {
		if p.project == 7 {
			require.Equal(t, firstGUID, p.projectGUID, "a project GUID is never overwritten")
		}
	}
}

func TestThePassLogsTheSpeedOfTheStampAndTheTimeThatIsLeft(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	rec := &recorder{}
	w.job.logger = slog.New(rec)
	slow := newWatched(w.store, 0)
	slow.hold = 0
	w.job.vectors = &delayed{Vectors: slow, wait: 5 * time.Millisecond}
	require.NoError(t, w.job.PassWith(context.Background(), Options{ProgressEvery: 2 * time.Millisecond, ExpectedPoints: 10_000}))
	_, ok := rec.find("vector guids: pass running", "points_per_second")
	require.True(t, ok, "no progress line with a speed")
	_, ok = rec.find("vector guids: pass running", "estimated_seconds_left")
	require.True(t, ok, "no progress line with an estimate")
	points, ok := rec.find("vector guids: pass ended", "points")
	require.True(t, ok)
	require.EqualValues(t, 35, points.Int64())
}

type delayed struct {
	Vectors
	wait time.Duration
}

func (d *delayed) StampGuidKeys(ctx context.Context, in *vectorv1.StampGuidKeysRequest, opts ...grpc.CallOption) (*vectorv1.StampGuidKeysResponse, error) {
	time.Sleep(d.wait)
	return d.Vectors.StampGuidKeys(ctx, in, opts...)
}

func TestCountPointsAddsTheGroupsOfTheProjects(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	got, err := CountPoints(context.Background(), w.store, []int64{7, 8}, uuid.NewString())
	require.NoError(t, err)
	require.EqualValues(t, 35, got)
	none, err := CountPoints(context.Background(), w.store, nil, uuid.NewString())
	require.NoError(t, err)
	require.Zero(t, none)
}

type recorder struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return nil
}
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) find(message, key string) (slog.Value, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.recs {
		if rec.Message != message {
			continue
		}
		var found slog.Value
		ok := false
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == key {
				found, ok = a.Value, true
			}
			return true
		})
		if ok {
			return found, true
		}
	}
	return slog.Value{}, false
}
