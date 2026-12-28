//go:build loadgate

package repos

// The ADR-0034 decision 15 load gate, against a REAL PostgreSQL
// (ELITEA_TEST_DATABASE_URL). It is behind the `loadgate` build tag because it
// is a measurement, not a unit test: CI runs it in its own job
// (.github/workflows/ci-handoff-loadgate.yml).
//
//	go test -tags loadgate -run TestLoadGate -v ./internal/infra/db/repos/
//
// Decision 15: "1,000 cloud turns publishing at the same time shows a p99
// publish time under 50 ms, no growth in Main's database connections, and no
// lock waits between threads." Each case runs 1,000 publishes, one per
// thread, through Main's pool (ELITEA_LOADGATE_MAX_CONNS, default 32; Main's
// ELITEA_DATABASE_MAX_CONNS allows 1-64), and samples pg_stat_activity on a
// separate connection while they run.
//
// The gated rate is the owner's decision (2026-10-15): 300 publishes per
// second (one every 3.3 ms; about 18 times the ADR's peak estimate of 17 per
// second). A GitHub runner drains about 1,500 publishes per second, so at
// 1,000 per second its p99 is the tail of a queue, not the handoff.
//
// GATED (p99 of the whole Publish call, the reads before the transaction, the
// pool wait and the transaction, under 50 ms; no row or transaction lock wait
// between threads; no pool growth past its maximum):
//   - 300/s, one thread per project;
//   - same-thread contention: the 300/s load plus 50 publishes released at
//     once on ONE thread (exactly one wins the compare-and-set; the others
//     answer a ref conflict without waiting), gated on the other threads;
//   - 20 threads per project at 300/s (a wait on the project's quota lock is
//     allowed, a row lock wait is not).
//
// RUN AND LOGGED, not gated: 300/s with a cold pool (the connection setup
// inside the window, for comparison), 1,000/s (the starts 1 ms apart) and the
// burst (all 1,000 released at one instant: p99 is the pool's drain time).
//
// Every window runs a stall canary (workspace_store_loadgate_stall_test.go,
// #2940): a gated window in which the runner stalled is invalid and measured
// again on a fresh fixture; the first stall-free window decides, and no
// stall-free window fails the case as "measurement invalid", never a pass.
//
// Every gated case starts with a warm pool (warmPool), as a running Main
// has. Each case logs the pool's new connections, empty acquires and acquire
// wait, and the GC pause, inside its window.
//
// "Lock waits between threads" are row and transaction lock waits
// (wait_event tuple, transactionid, relation, advisory ...). A relation
// EXTENSION wait (wait_event `extend`) is PostgreSQL allocating a new page for
// a growing table, held for microseconds and not a wait on another thread's
// row; it is logged and not counted.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore/workspacestoretest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	loadGateThreads = 1000
	// loadGateQuotaProjects is the project count of the same-project case:
	// 20 threads per project share its quota lock.
	loadGateQuotaProjects = 50
	loadGateP99           = 50 * time.Millisecond
)

type loadGateThread struct {
	thread  workspacestore.Thread
	owner   objectids.UserID
	content []byte
}

type loadGateSample struct {
	// lockWaiters counts row and transaction lock waits; extendWaiters the
	// relation extension waits.
	lockWaiters   int
	extendWaiters int
	// quotaWaiters counts waits on a project's quota lock (an advisory
	// lock): publishes of the SAME project serialise their quota check.
	quotaWaiters int
	backends     int
	// waits names the lock waits seen, as wait_event: left(query, 60).
	waits []string
	// otherWaits names the non-lock waits of active backends (IO, LWLock,
	// IPC: a WAL flush, a buffer read), one entry per waiting backend.
	otherWaits []string
}

func loadGateMaxConns(t *testing.T) int32 {
	raw := os.Getenv("ELITEA_LOADGATE_MAX_CONNS")
	if raw == "" {
		return 32
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 64 {
		t.Fatalf("ELITEA_LOADGATE_MAX_CONNS must be 1-64, got %q", raw)
	}
	return int32(value)
}

// loadGatePool opens Main's pool on the test database, with the configured
// maximum, and a separate connection for the sampler.
func loadGatePool(t *testing.T, setup *pgxpool.Pool, maxConns int32) (*pgxpool.Pool, *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	config := setup.Config().Copy()
	config.MaxConns = maxConns
	config.MinConns = 0
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sampler, err := pgx.ConnectConfig(ctx, setup.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sampler.Close(context.Background()) })
	return pool, sampler
}

// seedLoadGateThreads creates the handoff rows in HANDING_OFF at epoch 1, in
// the projects ProjectIDFromTestNumber(1) to (projects), and
// stores each thread's segment (checksum-verified, as on S3 and RustFS).
func seedLoadGateThreads(t *testing.T, pool *pgxpool.Pool, store *workspacestoretest.Store, count, projects int) []loadGateThread {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
INSERT INTO elitea_runtime.workspace_handoffs
    (project_id, conversation_uuid, handoff_id, state, epoch, owner_user_id, has_upstream)
SELECT lpad((1 + (n % $2))::text, 32, '0')::uuid, gen_random_uuid(), gen_random_uuid(), 'HANDING_OFF', 1, lpad((100000 + n)::text, 32, '0')::uuid, false
FROM generate_series(0, $1 - 1) AS n
RETURNING project_id, conversation_uuid::text, owner_user_id`, count, projects)
	if err != nil {
		t.Fatal(err)
	}
	threads := []loadGateThread{}
	for rows.Next() {
		var thread loadGateThread
		if err := rows.Scan(&thread.thread.ProjectID, &thread.thread.ConversationUUID, &thread.owner); err != nil {
			t.Fatal(err)
		}
		threads = append(threads, thread)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for index := range threads {
		threads[index].content = []byte(fmt.Sprintf("load gate segment %d %s", index, threads[index].thread.ConversationUUID))
		ref, err := storage.NewObjectRef(threads[index].thread.ProjectID.String(), storage.WorkspaceBucketName,
			workspacestore.ObjectKey(threads[index].thread.ConversationUUID, digestOf(threads[index].content)))
		if err != nil {
			t.Fatal(err)
		}
		store.SeedWithChecksum(ref, threads[index].content)
	}
	if _, err := pool.Exec(ctx, `ANALYZE elitea_runtime.workspace_handoffs`); err != nil {
		t.Fatal(err)
	}
	return threads
}

func loadGatePublish(thread loadGateThread, seed string) workspacestore.PublishRequest {
	return desktopPublish(thread.thread, thread.owner, 1, digestOf(thread.content), int64(len(thread.content)),
		workspacestore.RefUpdate{Name: workspacestore.RefBase, New: sha1Of(seed + "-base")},
		workspacestore.RefUpdate{Name: workspacestore.RefHandoff1, New: sha1Of(seed)})
}

// sampleDatabase polls pg_stat_activity until stop closes: the backends of
// this database other than the sampler, and those waiting on a lock. maxGap
// is the largest time between two samples beyond the poll's sleep: the
// database server's side of the stall canary (a query on pg_stat_activity
// touches no table a publish locks, so only a stalled server or pod delays it).
//
// The gap counts only once window closes (the publishes are released), not
// the goroutine setup before it. It includes the sample query's own time on
// purpose: a stalled server shows as a slow query.
func sampleDatabase(t *testing.T, sampler *pgx.Conn, pool *pgxpool.Pool, window, stop <-chan struct{}) (samples []loadGateSample, maxPoolConns int32, maxGap time.Duration) {
	t.Helper()
	ctx := context.Background()
	var last time.Time
	for {
		select {
		case <-stop:
			return samples, maxPoolConns, maxGap
		default:
		}
		select {
		case <-window:
			now := time.Now()
			if !last.IsZero() {
				maxGap = max(maxGap, now.Sub(last)-loadGateSamplePause)
			}
			last = now
		default:
		}
		var sample loadGateSample
		if err := sampler.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE wait_event_type = 'Lock' AND wait_event NOT IN ('extend', 'advisory')),
       count(*) FILTER (WHERE wait_event_type = 'Lock' AND wait_event = 'extend'),
       count(*) FILTER (WHERE wait_event_type = 'Lock' AND wait_event = 'advisory'), count(*),
       COALESCE(array_agg(DISTINCT wait_event || ': ' || left(regexp_replace(query, '\s+', ' ', 'g'), 60))
                FILTER (WHERE wait_event_type = 'Lock'), '{}'),
       COALESCE(array_agg(wait_event_type || ':' || wait_event)
                FILTER (WHERE state = 'active' AND wait_event_type IN ('IO', 'LWLock', 'IPC')), '{}')
FROM pg_stat_activity
WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'`).
			Scan(&sample.lockWaiters, &sample.extendWaiters, &sample.quotaWaiters, &sample.backends, &sample.waits,
				&sample.otherWaits); err != nil {
			t.Errorf("sample: %v", err)
			return samples, maxPoolConns, maxGap
		}
		samples = append(samples, sample)
		if total := pool.Stat().TotalConns(); total > maxPoolConns {
			maxPoolConns = total
		}
		// 2 ms, not faster: on a two-core runner a tighter poll is itself
		// load that competes with the publishes it measures.
		time.Sleep(loadGateSamplePause)
	}
}

// loadGateSamplePause is the sampler's sleep between two samples.
const loadGateSamplePause = 2 * time.Millisecond

func percentile(durations []time.Duration, p float64) time.Duration {
	sorted := append([]time.Duration(nil), durations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := int(float64(len(sorted))*p+0.5) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

type loadGateRun struct {
	durations    []time.Duration
	starts       []time.Duration // each publish's start after the common start
	errs         []error
	samples      []loadGateSample
	maxPoolConns int32
	wall         time.Duration
	// Pool facts inside the measured window: connections dialled, acquires
	// that found no idle connection, and the time spent waiting to acquire.
	newConns      int64
	emptyAcquires int64
	acquireWait   time.Duration
	gcPause       time.Duration
	// stall is what the canaries saw inside the window (#2940).
	stall loadGateStall
}

// runLoadGate starts every publish at its offset after a common start (all
// at once when offsets is nil) and samples the database while they run.
func runLoadGate(t *testing.T, pool *pgxpool.Pool, sampler *pgx.Conn, publishes []func() error, offsets []time.Duration) loadGateRun {
	t.Helper()
	run := loadGateRun{
		durations: make([]time.Duration, len(publishes)), starts: make([]time.Duration, len(publishes)),
		errs: make([]error, len(publishes)),
	}
	stop := make(chan struct{})
	sampled := make(chan struct{})
	start := make(chan struct{})
	go func() {
		run.samples, run.maxPoolConns, run.stall.sampler = sampleDatabase(t, sampler, pool, start, stop)
		close(sampled)
	}()
	var origin time.Time
	var ready, done sync.WaitGroup
	for index, publish := range publishes {
		ready.Add(1)
		done.Add(1)
		go func(index int, publish func() error) {
			defer done.Done()
			ready.Done()
			<-start
			if offsets != nil && offsets[index] > 0 {
				time.Sleep(offsets[index])
			}
			began := time.Now()
			run.starts[index] = began.Sub(origin)
			run.errs[index] = publish()
			run.durations[index] = time.Since(began)
		}(index, publish)
	}
	ready.Wait()
	before := pool.Stat()
	var gcBefore, gcAfter runtime.MemStats
	runtime.ReadMemStats(&gcBefore)
	canary := startStallCanary(loadGateCanaryInterval)
	origin = time.Now()
	close(start)
	done.Wait()
	run.wall = time.Since(origin)
	run.stall.scheduler, run.stall.schedulerAt = canary.Stop()
	after := pool.Stat()
	runtime.ReadMemStats(&gcAfter)
	run.newConns = after.NewConnsCount() - before.NewConnsCount()
	run.emptyAcquires = after.EmptyAcquireCount() - before.EmptyAcquireCount()
	run.acquireWait = after.AcquireDuration() - before.AcquireDuration()
	run.gcPause = time.Duration(gcAfter.PauseTotalNs - gcBefore.PauseTotalNs)
	close(stop)
	<-sampled
	return run
}

func (run loadGateRun) report(t *testing.T, name string, indexes []int) (p50, p99, max time.Duration) {
	t.Helper()
	durations := make([]time.Duration, 0, len(indexes))
	for _, index := range indexes {
		durations = append(durations, run.durations[index])
	}
	p50, p99, max = percentile(durations, 0.50), percentile(durations, 0.99), percentile(durations, 1)
	lockSamples, maxWaiters, maxBackends := 0, 0, 0
	waits := map[string]int{}
	for _, sample := range run.samples {
		if sample.lockWaiters > 0 {
			lockSamples++
		}
		for _, wait := range sample.waits {
			waits[wait]++
		}
		maxWaiters = max2(maxWaiters, sample.lockWaiters)
		maxBackends = max2(maxBackends, sample.backends)
	}
	t.Logf("%s: n=%d wall=%s p50=%s p99=%s max=%s | samples=%d with-lock-waits=%d max-lock-waiters=%d max-backends=%d max-pool-conns=%d",
		name, len(durations), run.wall.Round(time.Millisecond), p50.Round(10*time.Microsecond), p99.Round(10*time.Microsecond),
		max.Round(10*time.Microsecond), len(run.samples), lockSamples, maxWaiters, maxBackends, run.maxPoolConns)
	for wait, count := range waits {
		t.Logf("%s: lock wait seen in %d samples: %s", name, count, wait)
	}
	// The non-lock waits seen while the publishes ran, most frequent first:
	// a stall on the runner's disk shows as IO:WALSync / LWLock:WALWrite.
	other := map[string]int{}
	for _, sample := range run.samples {
		for _, wait := range sample.otherWaits {
			other[wait]++
		}
	}
	names := make([]string, 0, len(other))
	for wait := range other {
		names = append(names, wait)
	}
	sort.Slice(names, func(i, j int) bool { return other[names[i]] > other[names[j]] })
	if len(names) > 5 {
		names = names[:5]
	}
	top := make([]string, 0, len(names))
	for _, wait := range names {
		top = append(top, fmt.Sprintf("%s x%d", wait, other[wait]))
	}
	t.Logf("%s: non-lock waits in samples: %s", name, strings.Join(top, ", "))
	// Where the slowest 1% started, to tell a cold start (all at the
	// beginning) from a stall in the middle.
	slow := []time.Duration{}
	for _, index := range indexes {
		if run.durations[index] >= p99 {
			slow = append(slow, run.starts[index])
		}
	}
	sort.Slice(slow, func(i, j int) bool { return slow[i] < slow[j] })
	first, last := time.Duration(0), time.Duration(0)
	if len(slow) > 0 {
		first, last = slow[0], slow[len(slow)-1]
	}
	t.Logf("%s: pool in window: new-conns=%d empty-acquires=%d acquire-wait=%s gc-pause=%s | slowest 1%% started %s..%s",
		name, run.newConns, run.emptyAcquires, run.acquireWait.Round(time.Millisecond), run.gcPause.Round(time.Microsecond),
		first.Round(time.Millisecond), last.Round(time.Millisecond))
	t.Logf("%s: stall canary in window: %s (GOMAXPROCS=%d; a window above %s is invalid)", name, run.stall,
		runtime.GOMAXPROCS(0), loadGateStallThreshold)
	return p50, p99, max
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// loadGateFixture is one isolated database with 1,000 threads ready to
// publish, Main's pool and the sampler connection.
type loadGateFixture struct {
	setup   *pgxpool.Pool
	pool    *pgxpool.Pool
	sampler *pgx.Conn
	service *workspacestore.Service
	threads []loadGateThread
	// spare holds one more thread per connection; warm publishes on them.
	spare    []loadGateThread
	maxConns int32
}

// newLoadGateFixture seeds 1,000 threads over `projects` projects.
func newLoadGateFixture(t *testing.T, projects int) loadGateFixture {
	t.Helper()
	setup := newMigratedPostgresIntegrationPool(t)
	maxConns := loadGateMaxConns(t)
	pool, sampler := loadGatePool(t, setup, maxConns)
	store := workspacestoretest.New(true)
	store.Checksum = true
	service, _ := newWorkspaceStoreService(t, pool, store, defaultWorkspaceLimits())
	// One spare thread per connection of the pool, for warm.
	threads := seedLoadGateThreads(t, setup, store, loadGateThreads+int(maxConns), projects)
	// Each project's bucket exists, as it does after the upload grant that
	// comes before every publish.
	repo, err := NewWorkspaceStoreRepository(setup)
	if err != nil {
		t.Fatal(err)
	}
	for project := uint64(1); project <= uint64(projects); project++ {
		if _, err := repo.EnsureWorkspaceBucket(context.Background(), objectids.ProjectIDFromTestNumber(project)); err != nil {
			t.Fatalf("bucket of project %d: %v", project, err)
		}
	}
	setup.Reset()
	return loadGateFixture{setup: setup, pool: pool, sampler: sampler, service: service,
		threads: threads[:loadGateThreads], spare: threads[loadGateThreads:], maxConns: maxConns}
}

// close releases the fixture's pools and sampler before a re-measured
// window opens its own: three fixtures' pools at once would pass the
// server's max_connections. Their t.Cleanup closes again harmlessly and
// drops the database (on the helper's own admin connection).
func (f loadGateFixture) close() {
	f.setup.Close()
	f.pool.Close()
	_ = f.sampler.Close(context.Background())
}

// warm opens the fixture's pool before the measured window (warmPool), and
// each connection has published once.
func (f loadGateFixture) warm(t *testing.T) loadGateFixture {
	publishes := make([]func() error, 0, len(f.spare))
	for index, thread := range f.spare {
		publishes = append(publishes, f.publish(thread, "warm-"+strconv.Itoa(index)))
	}
	warmPool(t, f.pool, f.maxConns, publishes)
	// The spare threads leave no segment: a case counts one per thread.
	for _, table := range []string{"workspace_refs", "workspace_segments"} {
		for _, thread := range f.spare {
			if _, err := f.setup.Exec(context.Background(), `DELETE FROM elitea_runtime.`+table+` WHERE project_id = $1 AND conversation_uuid = $2::uuid`,
				thread.thread.ProjectID, thread.thread.ConversationUUID); err != nil {
				t.Fatalf("clean %s after the warm-up: %v", table, err)
			}
		}
	}
	f.setup.Reset()
	return f
}

func (f loadGateFixture) publish(thread loadGateThread, seed string) func() error {
	request := loadGatePublish(thread, seed)
	return func() error {
		_, err := f.service.Publish(context.Background(), request)
		return err
	}
}

// warmPool opens every connection of the pool and runs one publish on each,
// outside the measured window, then collects garbage: a running Main has a
// warm pool, and a cold pool makes the first publishes of a window pay the
// connection setup. An open connection is not enough: the first publish on
// one prepares its statements and fills the backend's catalog caches. The 10
// slowest of 1,000 publishes are the p99, and the first 10 of a window start
// together on 10 such connections (p99 67 ms on a busy node, all 10 in the
// first 34 ms, no wait event).
//
// publishes holds one publish per connection. Every other connection is held
// while one runs, so it can only take the free one.
func warmPool(t *testing.T, pool *pgxpool.Pool, maxConns int32, publishes []func() error) {
	t.Helper()
	ctx := context.Background()
	held := make([]*pgxpool.Conn, 0, maxConns)
	for range maxConns {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("warm the pool: %v", err)
		}
		if _, err := conn.Exec(ctx, `SELECT 1`); err != nil {
			t.Fatalf("warm the pool: %v", err)
		}
		held = append(held, conn)
	}
	growWorkspaceTables(t, held[0])
	settleDatabase(t, held[0])
	// After the settling: its VACUUM ends the cached plans of every backend.
	for index, publish := range publishes {
		held[index].Release()
		if err := publish(); err != nil {
			t.Fatalf("warm the pool: publish %d: %v", index, err)
		}
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("warm the pool: %v", err)
		}
		held[index] = conn
	}
	for _, conn := range held {
		conn.Release()
	}
	runtime.GC()
}

// growWorkspaceTables gives the tables a publish inserts into the free
// pages the window needs, before the window: twice a window's rows, written
// and deleted, and kept by settleDatabase's VACUUM (TRUNCATE false). A
// running Main's tables have free pages; the fixture's are empty, so every
// publish of a window extended them, and one slow extend on the runner's
// disk queued every other inserter behind the relation's extend lock (p99
// 88 ms, 40 samples waiting on `extend` of workspace_segments,
// IO:DataFileExtend, no row lock).
func growWorkspaceTables(t *testing.T, conn *pgxpool.Conn) {
	t.Helper()
	ctx := context.Background()
	rows := 2 * loadGateThreads
	// The nil GUID is no fixture project; the rows are deleted below.
	if _, err := conn.Exec(ctx, `
INSERT INTO elitea_runtime.workspace_segments
    (project_id, conversation_uuid, seq, epoch, kind, sha256, byte_length, refs, writer, object_key, physical_bucket)
SELECT '00000000-0000-0000-0000-000000000000'::uuid, gen_random_uuid(), 1, 1, 'PUSH', repeat('a', 64), 1,
       jsonb_build_object('refs/elitea/base', repeat('b', 40), 'refs/elitea/handoff/1', repeat('c', 40)),
       'desktop', 'workspaces/' || gen_random_uuid() || '/' || repeat('d', 64), 'workspace'
FROM generate_series(1, $1)`, rows); err != nil {
		t.Fatalf("grow workspace_segments: %v", err)
	}
	if _, err := conn.Exec(ctx, `
INSERT INTO elitea_runtime.workspace_refs (project_id, conversation_uuid, name, sha, seq)
SELECT '00000000-0000-0000-0000-000000000000'::uuid, gen_random_uuid(), name, repeat('e', 40), 1
FROM generate_series(1, $1), unnest(ARRAY['refs/elitea/base', 'refs/elitea/handoff/1']) AS name`, rows); err != nil {
		t.Fatalf("grow workspace_refs: %v", err)
	}
	for _, table := range []string{"workspace_segments", "workspace_refs"} {
		if _, err := conn.Exec(ctx, `DELETE FROM elitea_runtime.`+table+` WHERE project_id = '00000000-0000-0000-0000-000000000000'`); err != nil {
			t.Fatalf("grow %s: %v", table, err)
		}
	}
}

// settleDatabase runs, before the measured window, the background work that
// the fixture's seed makes due: autovacuum and analyze of the freshly
// written tables, and a checkpoint of their dirty pages. Started by the
// server inside the window, either one holds buffer content locks and WAL
// while the publishes run; one such stall put the 10 slowest of 1,000
// publishes into one 37 ms span (p99 76 ms, waits LWLock:BufferContent and
// WALWrite, no row lock) on an otherwise unchanged run. CHECKPOINT needs
// superuser or pg_checkpoint: without it the window is only vacuumed.
func settleDatabase(t *testing.T, conn *pgxpool.Conn) {
	t.Helper()
	ctx := context.Background()
	// TRUNCATE false keeps the empty pages growWorkspaceTables made.
	if _, err := conn.Exec(ctx, `VACUUM (ANALYZE, TRUNCATE false)`); err != nil {
		t.Fatalf("settle the database: vacuum: %v", err)
	}
	if _, err := conn.Exec(ctx, `CHECKPOINT`); err != nil {
		t.Logf("settle the database: no checkpoint (%v)", err)
	}
}

// loadGateRate is the gated publish rate per second (owner decision).
const loadGateRate = 300

// atRate spaces n starts at `rate` per second.
func atRate(n, rate int) []time.Duration {
	offsets := make([]time.Duration, n)
	for index := range offsets {
		offsets[index] = time.Duration(index) * time.Second / time.Duration(rate)
	}
	return offsets
}

// checkLocksAndConnections fails on a row or transaction lock wait beyond
// allowedWaiters, on a quota lock wait when quotaWaits is false, and on any
// connection growth.
func (f loadGateFixture) checkLocksAndConnections(t *testing.T, run loadGateRun, allowedWaiters int, quotaWaits bool) {
	t.Helper()
	if len(run.samples) < 10 {
		t.Errorf("only %d samples were taken; the lock-wait check proves nothing", len(run.samples))
	}
	for _, sample := range run.samples {
		if !quotaWaits && sample.quotaWaiters > 0 {
			t.Errorf("%d backends waited on a quota lock while every thread is in its own project: %v",
				sample.quotaWaiters, sample.waits)
			break
		}
	}
	for _, sample := range run.samples {
		if sample.lockWaiters > allowedWaiters {
			t.Errorf("%d backends waited on a row or transaction lock (at most %d may): %v",
				sample.lockWaiters, allowedWaiters, sample.waits)
			break
		}
	}
	for _, sample := range run.samples {
		if sample.backends > int(f.maxConns) {
			t.Errorf("the database saw %d backends, more than the pool's %d", sample.backends, f.maxConns)
			break
		}
	}
	if run.maxPoolConns > f.maxConns {
		t.Errorf("the pool grew to %d connections, above its maximum %d", run.maxPoolConns, f.maxConns)
	}
}

func allIndexes(n int) []int {
	out := make([]int, n)
	for index := range out {
		out[index] = index
	}
	return out
}

// loadGateWindow is one measured window of a case: its fixture (closed by
// the time the gate judges it), the run and the gated p99.
type loadGateWindow struct {
	f   loadGateFixture
	run loadGateRun
	p99 time.Duration
}

func (w loadGateWindow) reading() loadGateReading {
	return loadGateReading{p99: w.p99, stall: w.run.stall}
}

// attemptLabel names a re-measured window in the log.
func attemptLabel(label string, attempt int) string {
	if attempt > 1 {
		return fmt.Sprintf("%s (attempt %d)", label, attempt)
	}
	return label
}

// gatedWindow measures a gated case until a window is stall-free
// (measureStallFree, #2940) and returns that window for the gate; it fails
// the case as "measurement invalid" when no attempt gave one. Each attempt
// is a complete window on its own fixture, closed before the next opens.
func gatedWindow(t *testing.T, name string, measure func(attempt int) loadGateWindow) loadGateWindow {
	t.Helper()
	window, _, _, err := measureStallFree(t.Logf, name, loadGateAttempts, loadGateStallThreshold, loadGateP99,
		func(attempt int) (loadGateWindow, loadGateReading) {
			window := measure(attempt)
			window.f.close()
			return window, window.reading()
		})
	if err != nil {
		t.Fatal(err)
	}
	return window
}

func TestLoadGatePublishesAcrossThreads(t *testing.T) {
	for _, mode := range []struct {
		name    string
		offsets func(int) []time.Duration
		gated   bool
		cold    bool
	}{
		// The same 300/s with a COLD pool, logged only: the comparison that
		// shows what the connection setup costs inside the window.
		{"sustained_300_cold", func(n int) []time.Duration { return atRate(n, loadGateRate) }, false, true},
		{"sustained_300", func(n int) []time.Duration { return atRate(n, loadGateRate) }, true, false},
		{"sustained_1000", func(n int) []time.Duration { return atRate(n, 1000) }, false, false},
		{"burst", func(int) []time.Duration { return nil }, false, false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			label := "1000 threads, " + mode.name
			if !mode.gated {
				label += " (not gated)"
			}
			measure := func(attempt int) loadGateWindow {
				// One thread per project, as with personal projects: no two
				// publishes share a project's quota lock.
				f := newLoadGateFixture(t, loadGateThreads)
				if !mode.cold {
					f = f.warm(t)
				}
				publishes := make([]func() error, 0, len(f.threads))
				for index, thread := range f.threads {
					publishes = append(publishes, f.publish(thread, mode.name+"-"+strconv.Itoa(index)))
				}
				run := runLoadGate(t, f.pool, f.sampler, publishes, mode.offsets(len(publishes)))
				for index, err := range run.errs {
					if err != nil {
						t.Fatalf("publish %d: %v", index, err)
					}
				}
				_, p99, _ := run.report(t, attemptLabel(label, attempt), allIndexes(len(publishes)))
				var segments int
				if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.workspace_segments`).Scan(&segments); err != nil || segments != loadGateThreads {
					t.Fatalf("segments = %d, %v; want one per thread", segments, err)
				}
				return loadGateWindow{f: f, run: run, p99: p99}
			}
			if !mode.gated {
				// Logged, not gated: one window, its canary in the log.
				measure(1).f.close()
				return
			}
			window := gatedWindow(t, label, measure)
			if err := checkP99("publish", window.reading(), loadGateP99); err != nil {
				t.Error(err)
			}
			// 1,000 DIFFERENT threads: no backend may wait on another's row.
			window.f.checkLocksAndConnections(t, window.run, 0, false)
		})
	}
}

func TestLoadGateSameThreadContention(t *testing.T) {
	const contenders = 50
	window := gatedWindow(t, "other threads", func(attempt int) loadGateWindow {
		f := newLoadGateFixture(t, loadGateThreads).warm(t)
		hot := f.threads[0]
		var wins, conflicts atomic.Int64
		publishes := make([]func() error, 0, contenders+len(f.threads)-1)
		offsets := []time.Duration{}
		// 50 publishes of the SAME first snapshot on the hot thread, released
		// at once, each with a different handoff/1 value and no expected old
		// value: exactly one creates the refs; the others answer thread_busy
		// without a database round trip, or a ref conflict once the winner
		// committed.
		for index := 0; index < contenders; index++ {
			request := loadGatePublish(hot, "hot-"+strconv.Itoa(index))
			request.Refs[0].New = sha1Of("hot-base")
			publishes = append(publishes, func() error {
				_, err := f.service.Publish(context.Background(), request)
				// A loser answers thread_busy (a publish of the thread is in
				// flight) or, once the winner committed, a real ref conflict.
				var conflict *workspacestore.RefConflictError
				switch {
				case err == nil:
					wins.Add(1)
					return nil
				case errors.As(err, &conflict), errors.Is(err, workspacestore.ErrThreadBusy):
					conflicts.Add(1)
					return nil
				default:
					return err
				}
			})
			// Released together in the middle of the run.
			offsets = append(offsets, time.Duration(len(f.threads)/2)*time.Second/loadGateRate)
		}
		others := []int{}
		spread := atRate(len(f.threads)-1, loadGateRate)
		for index, thread := range f.threads[1:] {
			others = append(others, len(publishes))
			publishes = append(publishes, f.publish(thread, "other-"+strconv.Itoa(index)))
			offsets = append(offsets, spread[index])
		}
		run := runLoadGate(t, f.pool, f.sampler, publishes, offsets)
		for index, err := range run.errs {
			if err != nil {
				t.Fatalf("publish %d: %v", index, err)
			}
		}
		run.report(t, attemptLabel("hot thread", attempt), allIndexes(contenders))
		_, p99, _ := run.report(t, attemptLabel("other threads", attempt), others)
		// Exactly one winner holds in every window, stalled or not.
		if wins.Load() != 1 || conflicts.Load() != contenders-1 {
			t.Fatalf("hot thread: %d wins, %d conflicts; want 1 and %d", wins.Load(), conflicts.Load(), contenders-1)
		}
		var seq int64
		if err := f.pool.QueryRow(context.Background(), `
SELECT last_seq FROM elitea_runtime.workspace_handoffs WHERE project_id = $1 AND conversation_uuid = $2::uuid`,
			hot.thread.ProjectID, hot.thread.ConversationUUID).Scan(&seq); err != nil || seq != 1 {
			t.Fatalf("hot thread last_seq = %d, %v; want 1", seq, err)
		}
		return loadGateWindow{f: f, run: run, p99: p99}
	})
	if err := checkP99("other threads' (under same-thread contention)", window.reading(), loadGateP99); err != nil {
		t.Error(err)
	}
	// Only the hot thread's other publishers may wait on its row lock.
	window.f.checkLocksAndConnections(t, window.run, contenders-1, false)
}

// TestLoadGateSameProjectQuota: 1,000 threads in 50 projects (20 each), at
// the gated rate. Publishes of one project serialise only on the project's quota
// lock, held for one SUM and the commit (ADR-0034 decision 11, the
// max_project_workspace_gb ceiling); they never wait on each other's rows,
// and p99 stays under the gate.
func TestLoadGateSameProjectQuota(t *testing.T) {
	const label = "1000 threads in 50 projects, 300/s"
	window := gatedWindow(t, label, func(attempt int) loadGateWindow {
		f := newLoadGateFixture(t, loadGateQuotaProjects).warm(t)
		publishes := make([]func() error, 0, len(f.threads))
		for index, thread := range f.threads {
			publishes = append(publishes, f.publish(thread, "quota-"+strconv.Itoa(index)))
		}
		run := runLoadGate(t, f.pool, f.sampler, publishes, atRate(len(publishes), loadGateRate))
		for index, err := range run.errs {
			if err != nil {
				t.Fatalf("publish %d: %v", index, err)
			}
		}
		_, p99, _ := run.report(t, attemptLabel(label, attempt), allIndexes(len(publishes)))
		return loadGateWindow{f: f, run: run, p99: p99}
	})
	if err := checkP99("publish", window.reading(), loadGateP99); err != nil {
		t.Error(err)
	}
	window.f.checkLocksAndConnections(t, window.run, 0, true)
}
