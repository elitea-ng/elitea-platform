package upgrade_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func adminDSN(t *testing.T) string {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the state store tests")
	}
	return dsn
}

// pgStore is a store on a state database of its own name, dropped at the end.
func pgStore(t *testing.T) (*upgrade.PgStore, string, string) {
	t.Helper()
	dsn := adminDSN(t)
	name := fmt.Sprintf("elitea_upgrade_t_%d_%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, dsn)
		if err == nil {
			_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
			_ = conn.Close(ctx)
		}
	})
	return upgrade.NewPgStoreIn(dsn, name), dsn, name
}

func exists(t *testing.T, dsn, name string) bool {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	var has bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&has))
	return has
}

func TestPgPeekCreatesNothing(t *testing.T) {
	store, dsn, name := pgStore(t)
	run, err := store.Peek(ctxT(t))
	require.NoError(t, err)
	require.Nil(t, run)
	require.False(t, exists(t, dsn, name), "a peek must not create the state database")

	none := upgrade.NewPgStore("")
	run, err = none.Peek(ctxT(t))
	require.NoError(t, err)
	require.Nil(t, run, "no admin DSN: no run, and no error")
	_, err = none.Acquire(ctxT(t), 0)
	exitOf(t, err, upgrade.ExitRefused)
}

func TestPgRunRecordSurvivesAndTheEpochRisesOnResume(t *testing.T) {
	store, dsn, name := pgStore(t)
	ctx := ctxT(t)
	s1, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	require.True(t, exists(t, dsn, name), "acquire creates the state database")
	require.Nil(t, s1.Latest())

	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	run, err := s1.Begin(ctx, "0123456789ab", []upgrade.Database{{Role: "main", Name: "app"}}, now)
	require.NoError(t, err)
	require.EqualValues(t, 1, run.Epoch)
	require.NoError(t, s1.Update(ctx, func(r *upgrade.Run) {
		r.Phase = upgrade.PhaseWork
		r.WindowStart = now
		r.Intent = &upgrade.SwapIntent{Order: []string{"app"}, Recorded: now}
		r.WorkDone = []string{"migrate"}
		r.Steps = []upgrade.StepTiming{{Step: "copy", Started: now, Finished: now.Add(time.Minute), Outcome: "ok"}}
		r.Epoch = 99 // a part cannot change the epoch
	}))
	require.EqualValues(t, 1, s1.Run().Epoch)

	// Peek reads it with no lock, while the session holds the lock.
	peeked, err := store.Peek(ctx)
	require.NoError(t, err)
	require.Equal(t, upgrade.PhaseWork, peeked.Phase)
	require.True(t, peeked.Intent.Recorded.Equal(now))
	require.Equal(t, []string{"migrate"}, peeked.WorkDone)
	require.Equal(t, time.Minute, peeked.Steps[0].Duration())

	require.NoError(t, s1.Release(ctx))
	s2, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	defer func() { _ = s2.Release(ctx) }()
	require.NotNil(t, s2.Latest())
	require.EqualValues(t, 2, s2.Latest().Epoch, "a resumed run has a higher epoch")
	require.Equal(t, upgrade.PhaseWork, s2.Run().Phase)

	// A finished run is not resumed: the epoch stays.
	require.NoError(t, s2.Update(ctx, func(r *upgrade.Run) { r.State = upgrade.StateFinished }))
	require.NoError(t, s2.Release(ctx))
	s3, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	defer func() { _ = s3.Release(ctx) }()
	require.EqualValues(t, 2, s3.Latest().Epoch)
	_, err = s3.Begin(ctx, "0123456789ac", nil, now.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, "0123456789ac", s3.Run().ID)
}

func TestPgOnlyOneInstanceHoldsTheLock(t *testing.T) {
	store, _, _ := pgStore(t)
	ctx := ctxT(t)
	s1, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	_, err = store.Acquire(ctx, 0)
	require.ErrorIs(t, err, upgrade.ErrBusy)

	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = s1.Release(context.Background())
	}()
	s2, err := store.Acquire(ctx, 5*time.Second)
	require.NoError(t, err, "a second instance waits for the first")
	require.NoError(t, s2.Release(ctx))
}

// The lock lives as long as the session. When the session ends, the lock is
// free, which is how the next instance and the watchdog know nobody is at work.
func TestPgADeadSessionFreesTheLockAndCannotWrite(t *testing.T) {
	store, dsn, name := pgStore(t)
	ctx := ctxT(t)
	s1, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	_, err = s1.Begin(ctx, "0123456789ab", nil, time.Now().UTC())
	require.NoError(t, err)

	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	_, err = admin.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
	require.NoError(t, err)

	s2, err := store.Acquire(ctx, 5*time.Second)
	require.NoError(t, err)
	defer func() { _ = s2.Release(ctx) }()
	require.NotNil(t, s2.Latest())
	require.EqualValues(t, 2, s2.Latest().Epoch)

	err = s1.Update(ctx, func(r *upgrade.Run) { r.Phase = upgrade.PhaseCopy })
	require.ErrorIs(t, err, upgrade.ErrLockLost, "the old instance cannot write")
	require.ErrorIs(t, s1.Guard(ctx), upgrade.ErrLockLost)
}

func TestPgAnInstanceWithAnOldEpochCannotWrite(t *testing.T) {
	store, dsn, name := pgStore(t)
	ctx := ctxT(t)
	s1, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	_, err = s1.Begin(ctx, "0123456789ab", nil, time.Now().UTC())
	require.NoError(t, err)

	// Another instance took over: its epoch is in the table.
	conn, err := pgx.ConnectConfig(ctx, mustConfig(t, dsn, name))
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `UPDATE run SET epoch = epoch + 5`)
	require.NoError(t, err)

	require.ErrorIs(t, s1.Update(ctx, func(r *upgrade.Run) { r.Phase = upgrade.PhaseCopy }), upgrade.ErrStaleEpoch)
	require.ErrorIs(t, s1.Guard(ctx), upgrade.ErrStaleEpoch)
	_, err = s1.SaveOnce(ctx, upgrade.ScopeRun, "k", "k", []byte("v"))
	require.ErrorIs(t, err, upgrade.ErrStaleEpoch)
	require.ErrorIs(t, s1.Heartbeat(ctx, time.Now()), upgrade.ErrStaleEpoch)
	// A stale instance writes no saved value either.
	var n int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM saved`).Scan(&n))
	require.Zero(t, n)
}

func mustConfig(t *testing.T, dsn, name string) *pgx.ConnConfig {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.Database = name
	return cfg
}

func TestPgSavedValuesKeepTheFirstOne(t *testing.T) {
	store, _, _ := pgStore(t)
	ctx := ctxT(t)
	s, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	_, err = s.Begin(ctx, "0123456789ab", nil, time.Now().UTC())
	require.NoError(t, err)

	got, err := s.SaveOnce(ctx, upgrade.ScopeRun, "replicas", "worker", []byte("3"))
	require.NoError(t, err)
	require.Equal(t, "3", string(got))
	// A live read after a crash would give 0. The saved value wins.
	got, err = s.SaveOnce(ctx, upgrade.ScopeRun, "replicas", "worker", []byte("0"))
	require.NoError(t, err)
	require.Equal(t, "3", string(got))
	_, err = s.SaveOnce(ctx, upgrade.ScopeRun, "replicas", "main", []byte("2"))
	require.NoError(t, err)
	all, err := s.Saved(ctx, upgrade.ScopeRun, "replicas")
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"worker": []byte("3"), "main": []byte("2")}, all)

	// Stable values live across runs; run values do not.
	_, err = s.SaveOnce(ctx, upgrade.ScopeStable, "project_guid", "7", []byte("guid-7"))
	require.NoError(t, err)
	require.NoError(t, s.Update(ctx, func(r *upgrade.Run) { r.State = upgrade.StateReturned }))
	_, err = s.Begin(ctx, "0123456789ac", nil, time.Now().UTC())
	require.NoError(t, err)
	stable, err := s.Saved(ctx, upgrade.ScopeStable, "project_guid")
	require.NoError(t, err)
	require.Equal(t, "guid-7", string(stable["7"]))
	fresh, err := s.Saved(ctx, upgrade.ScopeRun, "replicas")
	require.NoError(t, err)
	require.Empty(t, fresh, "the second run starts with no saved counts")
	got, err = s.SaveOnce(ctx, upgrade.ScopeStable, "project_guid", "7", []byte("another"))
	require.NoError(t, err)
	require.Equal(t, "guid-7", string(got), "an earlier attempt's GUID is kept")
}

// pgx closes the connection when a query's context is cancelled, and the lock
// goes with it. The session must not take the caller's cancellation.
func TestPgACancelledContextDoesNotLoseTheLock(t *testing.T) {
	store, _, _ := pgStore(t)
	ctx := ctxT(t)
	s, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	defer func() { _ = s.Release(ctx) }()
	_, err = s.Begin(ctx, "0123456789ab", nil, time.Now().UTC())
	require.NoError(t, err)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, s.Update(cancelled, func(r *upgrade.Run) { r.Phase = upgrade.PhaseCopy }), "the record of a step that was cut off is still written")
	require.NoError(t, s.Guard(cancelled))
	require.NoError(t, s.Update(ctx, func(r *upgrade.Run) { r.Phase = upgrade.PhaseWork }))
	_, err = store.Acquire(ctx, 0)
	require.ErrorIs(t, err, upgrade.ErrBusy, "the lock is still held")
}

func TestPgHeartbeatIsWritten(t *testing.T) {
	store, _, _ := pgStore(t)
	ctx := ctxT(t)
	s, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	defer func() { _ = s.Release(ctx) }()
	start := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	_, err = s.Begin(ctx, "0123456789ab", nil, start)
	require.NoError(t, err)
	require.NoError(t, s.Heartbeat(ctx, start.Add(7*time.Minute)))
	peeked, err := store.Peek(ctx)
	require.NoError(t, err)
	require.True(t, peeked.Heartbeat.Equal(start.Add(7*time.Minute)))
}

// The orchestrator on the real store: a full upgrade, a kill, a resume.
func TestPgTheOrchestratorResumesAfterAKill(t *testing.T) {
	store, _, _ := pgStore(t)
	h := newHarness(t)
	h.mutate = func(d *upgrade.Deps) { d.Store = store }
	h.killAt("after:work:convert")
	wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
	require.True(t, wasKilled)
	h.noKill()
	before, err := store.Peek(ctxT(t))
	require.NoError(t, err)
	require.Equal(t, upgrade.StateActive, before.State)

	require.NoError(t, h.upgrade())
	require.NoError(t, h.open())
	after, err := store.Peek(ctxT(t))
	require.NoError(t, err)
	require.Equal(t, before.ID, after.ID)
	require.Equal(t, upgrade.StateFinished, after.State)
	require.Greater(t, after.Epoch, before.Epoch, "every take-over raises the epoch")
}
