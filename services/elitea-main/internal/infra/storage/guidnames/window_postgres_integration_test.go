package guidnames

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

var windowConfig = storage.Config{Backend: "s3", Container: "bucket"}

// seedSix puts six objects in each of the projects 7 and 8.
func seedSix(t *testing.T, m *memory) int {
	t.Helper()
	for _, project := range []string{"7", "8"} {
		for i := range 6 {
			put(t, m, ref(t, project, "docs", string(rune('a'+i))+".txt"), project+string(rune('a'+i)))
		}
	}
	return 12
}

// Projects are compared side by side and the objects of all of them share the
// workers. The window of the upgrade depends on both.
func TestProjectsRunSideBySideAndTheWorkersAreBounded(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seedSix(t, m)
	var (
		mu       sync.Mutex
		inflight = map[string]int{}
		total    int
		maxTotal int
		both     = make(chan struct{})
		once     sync.Once
		bothSeen bool
	)
	m.onCopy = func(src storage.ObjectRef) {
		mu.Lock()
		inflight[src.ProjectID()]++
		total++
		maxTotal = max(maxTotal, total)
		if inflight["7"] > 0 && inflight["8"] > 0 {
			bothSeen = true
			once.Do(func() { close(both) })
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(300 * time.Millisecond):
		}
		time.Sleep(40 * time.Millisecond) // long enough for every free worker to start
		mu.Lock()
		inflight[src.ProjectID()]--
		total--
		mu.Unlock()
	}
	set, _ := open(t, pool, m, ModeCopy)
	require.NoError(t, set.PassWith(context.Background(), PassOptions{ObjectWorkers: 4, ProjectWorkers: 2}))
	requireEqualLists(t, m, n)
	require.True(t, bothSeen, "the two projects were never copied at the same time")
	require.LessOrEqual(t, maxTotal, 4, "more objects at a time than workers")
	require.GreaterOrEqual(t, maxTotal, 2)
	require.True(t, status(t, pool).Equal)
}

func TestOneProjectAtATimeIsTheDefault(t *testing.T) {
	pool, m := database(t), newMemory()
	seedSix(t, m)
	var mu sync.Mutex
	inflight := map[string]int{}
	overlap := false
	m.onCopy = func(src storage.ObjectRef) {
		mu.Lock()
		inflight[src.ProjectID()]++
		if inflight["7"] > 0 && inflight["8"] > 0 {
			overlap = true
		}
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		inflight[src.ProjectID()]--
		mu.Unlock()
	}
	set, _ := open(t, pool, m, ModeCopy)
	require.NoError(t, set.Pass(context.Background()))
	require.False(t, overlap, "the routine runs one project at a time")
}

// A copy whose old name is gone must go: an object deleted after the first pass,
// and a copy that an attempt left for an object that is gone since.
func TestACopyWhoseOldNameIsGoneIsDeleted(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seedSix(t, m)
	set, _ := open(t, pool, m, ModeCopy)
	require.NoError(t, set.Pass(context.Background()))
	requireEqualLists(t, m, n)

	ctx := context.Background()
	require.NoError(t, m.Delete(ctx, ref(t, "7", "docs", "c.txt"))) // deleted by a server that did not know the copies
	stray := ref(t, "8", "docs", "never-existed.txt").WithProjectGUID(projectGUIDs["8"])
	put(t, m, stray, "left by an earlier attempt")

	require.NoError(t, set.PassWith(ctx, PassOptions{ObjectWorkers: 8, ProjectWorkers: 2}))
	requireEqualLists(t, m, n-1)
	_, err := m.Stat(ctx, stray)
	require.ErrorIs(t, err, storage.ErrNotFound)
	require.True(t, status(t, pool).Equal)
}

// An address that an old server gave out is used after the first pass. Only a
// pass that starts after that moment proves the names equal.
func TestAnUploadThroughAnOldAddressIsFoundByThePassAfterTheWait(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seedSix(t, m)
	set, _ := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))

	time.Sleep(20 * time.Millisecond)
	late := ref(t, "7", "docs", "late.bin")
	put(t, m, late, "arrived through an address") // no mark: no server saw it
	time.Sleep(20 * time.Millisecond)
	closedAt := time.Now()
	time.Sleep(20 * time.Millisecond)

	s := status(t, pool)
	require.True(t, s.Equal, "the first pass found both lists equal; it could not see the late object")
	require.False(t, s.EqualSince(closedAt), "a pass that started before the addresses closed proves nothing")

	require.NoError(t, set.Pass(ctx))
	require.True(t, status(t, pool).EqualSince(closedAt))
	_, twins := m.lists("7", projectGUIDs["7"])
	require.Equal(t, "arrived through an address", twins["b/docs/o/late.bin"])
	requireEqualLists(t, m, n+1)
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

func TestThePassLogsItsSpeedAndTheTimeThatIsLeft(t *testing.T) {
	pool, m := database(t), newMemory()
	seedSix(t, m)
	m.onCopy = func(storage.ObjectRef) { time.Sleep(10 * time.Millisecond) }
	rec := &recorder{}
	set := NewSet(pool, ModeCopy, slog.New(rec))
	set.pageSize = 3
	_, err := set.Wrap(context.Background(), m, windowConfig)
	require.NoError(t, err)

	require.NoError(t, set.PassWith(context.Background(), PassOptions{ObjectWorkers: 1, ProgressEvery: 5 * time.Millisecond, ExpectedObjects: 1000}))
	_, ok := rec.find("guid copies: pass running", "objects_per_second")
	require.True(t, ok, "no progress line with a speed")
	_, ok = rec.find("guid copies: pass running", "estimated_seconds_left")
	require.True(t, ok, "no progress line with an estimate")
	done, ok := rec.find("guid copies: pass ended", "objects")
	require.True(t, ok)
	require.EqualValues(t, 12, done.Int64(), "the objects are counted once, though a project is compared in more than one round")

	// Without the option nothing is logged.
	quiet := &recorder{}
	set2 := NewSet(pool, ModeCopy, slog.New(quiet))
	_, err = set2.Wrap(context.Background(), m, windowConfig)
	require.NoError(t, err)
	require.NoError(t, set2.Pass(context.Background()))
	_, ok = quiet.find("guid copies: pass ended", "objects")
	require.False(t, ok)
}

func TestCountObjectsListsTheObjectsOfTheProjects(t *testing.T) {
	m := newMemory()
	seed(t, m)
	platform, err := storage.NewPlatformObjectRef("branding", "logo.svg")
	require.NoError(t, err)
	put(t, m, platform, "logo")
	got, err := CountObjects(context.Background(), m, windowConfig, []int64{7, 8})
	require.NoError(t, err)
	require.EqualValues(t, 12, got, "the object of the platform belongs to no project")
}

// After the switch the old names are deleted, for projects whose two names the
// upgrade proved equal, and the state tables go with them.
func TestTheOldNamesAreRemovedAfterTheProofAndTheTablesGo(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seedSix(t, m)
	platform, err := storage.NewPlatformObjectRef("branding", "logo.svg")
	require.NoError(t, err)
	put(t, m, platform, "logo")
	set, _ := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))

	done, err := RemoveOldNames(ctx, pool, m, windowConfig, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, RemovedOld{Projects: 2, Objects: int64(n)}, done)
	for project, guid := range projectGUIDs {
		old, twins := m.lists(project, guid)
		require.Empty(t, old, "project %s keeps its old names", project)
		require.Len(t, twins, 6, "project %s lost a name with the GUID", project)
	}
	_, err = m.Stat(ctx, platform)
	require.NoError(t, err, "the object of the platform is not touched")

	// A second call finds nothing to do, and the tables go.
	again, err := RemoveOldNames(ctx, pool, m, windowConfig, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Zero(t, again.Objects)
	require.NoError(t, DropState(ctx, pool))
	var table *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('elitea_storage.guid_projects')::text`).Scan(&table))
	require.Nil(t, table)
	gone, err := RemoveOldNames(ctx, pool, m, windowConfig, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "a clean-up that is repeated after the tables went does nothing")
	require.Zero(t, gone.Projects)
}

func TestNothingIsRemovedWhenAProjectWasNeverProvedEqual(t *testing.T) {
	pool, m := database(t), newMemory()
	n := seedSix(t, m)
	set, _ := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))
	_, err := pool.Exec(ctx, `UPDATE elitea_storage.guid_projects SET clean_started_at = NULL WHERE project_id = 8`)
	require.NoError(t, err)

	_, err = RemoveOldNames(ctx, pool, m, windowConfig, slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, "project 8 has no clean comparison")
	require.Len(t, m.objects, 2*n, "not even the objects of the project that was proven equal are deleted")
}

func TestObjectsOfAnAttemptThatDidNotFinishAreRemovedAndLiveOnesStay(t *testing.T) {
	pool, m := database(t), newMemory()
	seedSix(t, m)
	set, _ := open(t, pool, m, ModeCopy)
	ctx := context.Background()
	require.NoError(t, set.Pass(ctx))

	abandoned := uuid.New()
	base, err := storage.NewPreSwitchProjectRef("7")
	require.NoError(t, err)
	for _, key := range []string{"b/docs/o/x", "b/docs/o/y"} {
		put(t, m, base.WithProjectGUID(abandoned).Named(key), "from a lost attempt")
	}
	before := len(m.objects)
	removed, err := RemoveAbandoned(ctx, pool, m, windowConfig,
		[]uuid.UUID{abandoned, projectGUIDs["7"], projectGUIDs["8"]},
		map[uuid.UUID]bool{projectGUIDs["7"]: true, projectGUIDs["8"]: true}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.EqualValues(t, 2, removed)
	require.Len(t, m.objects, before-2)
	requireEqualLists(t, m, 12)
}
