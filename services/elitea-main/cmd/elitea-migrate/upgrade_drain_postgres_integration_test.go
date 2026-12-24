package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// drainSchema is the part of an old release that the drainer reads.
var drainSchema = []string{
	`CREATE SCHEMA centry; CREATE TABLE centry.platform_config (section varchar(64) NOT NULL, key varchar(128) NOT NULL, value jsonb NOT NULL,
	   updated_at timestamp NOT NULL DEFAULT now(), updated_by varchar(255), PRIMARY KEY (section, key))`,
	`CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.execution_jobs (execution_id text NOT NULL, generation bigint NOT NULL DEFAULT 1, state text NOT NULL)`,
	`CREATE TABLE elitea_runtime.security_audit_outbox (id bigserial PRIMARY KEY, stored_at timestamptz, exported_at timestamptz)`,
	`CREATE SCHEMA gateway; CREATE TABLE gateway.llm_budget_accumulators (scope text NOT NULL, scope_id text NOT NULL, period_start timestamptz NOT NULL, accumulated_cost numeric NOT NULL)`,
}

// drainFixture is a drainer on a database, a ledger, and a clock that the waits move.
type drainFixture struct {
	t     *testing.T
	url   string
	db    string
	conn  *pgx.Conn
	clock *upgradetest.Clock
	env   upgrade.Env
	d     *drainer
	// onSleep runs at every pause of a wait, with the number of the pause.
	onSleep func(n int)
	sleeps  int
}

func newDrainFixture(t *testing.T, seed ...string) *drainFixture {
	t.Helper()
	if len(seed) == 0 {
		seed = drainSchema
	}
	url, name := newUpgradeDatabase(t, seed...)
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(url)
	require.NoError(t, err)
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })

	store := upgradetest.NewMemStore()
	sess, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	clock := upgradetest.NewClock()
	_, err = sess.Begin(ctx, "0123456789ab", upgradetest.Databases(), clock.Now())
	require.NoError(t, err)
	f := &drainFixture{t: t, url: url, db: name, conn: conn, clock: clock}
	f.env = upgrade.Env{Ledger: sess, Log: quiet, Clock: clock, Bounds: upgrade.DefaultBounds()}
	f.d = &drainer{
		dsn:      url,
		streams:  func() (guidswitch.CommandStreams, func(), error) { return nil, func() {}, nil },
		counters: func() (guidswitch.BudgetCounters, func(), error) { return nil, func() {}, nil },
		waiter: func(upgrade.Env) upgrade.Waiter {
			return upgrade.Waiter{Clock: clock, Every: 5 * time.Second, Sleep: func(_ context.Context, d time.Duration) error {
				f.sleeps++
				clock.Advance(d)
				if f.onSleep != nil {
					f.onSleep(f.sleeps)
				}
				return nil
			}}
		},
	}
	return f
}

func (f *drainFixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.conn.Exec(context.Background(), sql, args...)
	require.NoError(f.t, err, sql)
}

func (f *drainFixture) maintenance() (string, bool) {
	f.t.Helper()
	var raw string
	err := f.conn.QueryRow(context.Background(), `SELECT value::text FROM centry.platform_config WHERE section = 'maintenance' AND key = 'maintenance_enabled'`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	require.NoError(f.t, err)
	return raw, true
}

// sessions counts the sessions on the database other than the test's own. A
// session that its client closed is listed until its server process ended, so a
// count above zero is read again for a moment before it is believed.
func (f *drainFixture) sessions() int {
	f.t.Helper()
	var n int
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		require.NoError(f.t, f.conn.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, f.db).Scan(&n))
		if n == 0 || time.Now().After(deadline) {
			return n
		}
	}
}

func TestMaintenanceIsSetAndPutBackToWhatItWas(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		before   string // "" means no row
		wantBack string // "" means no row
	}{
		{"no row before", "", ""},
		{"was off", "false", "false"},
		{"was already on", "true", "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDrainFixture(t)
			if tc.before != "" {
				f.exec(`INSERT INTO centry.platform_config (section, key, value) VALUES ('maintenance', 'maintenance_enabled', $1::jsonb)`, tc.before)
				f.exec(`INSERT INTO centry.platform_config (section, key, value) VALUES ('maintenance', 'maintenance_title', '"Back soon"')`)
			}
			require.NoError(t, f.d.EnterMaintenance(ctx, f.env))
			got, ok := f.maintenance()
			require.True(t, ok)
			require.Equal(t, "true", got, "callers without an administration permission get 503")
			require.Zero(t, f.sessions(), "the drainer keeps no session on the database between two calls")

			// A second call after a kill (the first one already set it) must not save
			// the value that it set itself.
			require.NoError(t, f.d.EnterMaintenance(ctx, f.env))

			require.NoError(t, f.d.LeaveMaintenance(ctx, f.env))
			got, ok = f.maintenance()
			require.Equal(t, tc.wantBack != "", ok)
			require.Equal(t, tc.wantBack, got)
			if tc.before != "" {
				var title string
				require.NoError(t, f.conn.QueryRow(ctx, `SELECT value #>> '{}' FROM centry.platform_config WHERE key = 'maintenance_title'`).Scan(&title))
				require.Equal(t, "Back soon", title, "the other settings of the section are not touched")
			}
			require.Zero(t, f.sessions())
			require.NoError(t, f.d.LeaveMaintenance(ctx, f.env), "leaving twice is safe")
		})
	}
}

func TestAReleaseWithoutTheSettingIsSkipped(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t, `CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.execution_jobs (execution_id text NOT NULL, generation bigint NOT NULL DEFAULT 1, state text NOT NULL)`)
	require.NoError(t, f.d.EnterMaintenance(ctx, f.env))
	require.NoError(t, f.d.LeaveMaintenance(ctx, f.env))
	require.Zero(t, f.sessions())
}

func TestTheWaitForRunsEndsWhenTheLastRunEnds(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	f.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, state) VALUES ('a', 'RUNNING'), ('b', 'PENDING'), ('c', 'SUCCEEDED')`)
	f.onSleep = func(n int) {
		switch n {
		case 2:
			f.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'SUCCEEDED' WHERE execution_id = 'a'`)
		case 4:
			f.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'FAILED' WHERE execution_id = 'b'`)
		}
	}
	start := f.clock.Now()
	left, err := f.d.WaitRuns(ctx, f.env, 10*time.Minute)
	require.NoError(t, err)
	require.Zero(t, left)
	require.Equal(t, 20*time.Second, f.clock.Now().Sub(start), "four pauses of 5 s, then the last run was over")
	require.Zero(t, f.sessions())
}

// A run that does not end is not a failure: the bound runs out and the run is
// ended later, on the copy. The count says how many were left.
func TestTheWaitForRunsGivesUpAtTheBoundAndSaysHowManyAreLeft(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	f.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, state) VALUES ('a', 'RUNNING'), ('b', 'SETTLING')`)
	start := f.clock.Now()
	left, err := f.d.WaitRuns(ctx, f.env, 30*time.Second)
	require.NoError(t, err)
	require.Equal(t, 2, left)
	require.Equal(t, 30*time.Second, f.clock.Now().Sub(start))
	require.Zero(t, f.sessions())
}

func TestSettleWaitsForTheAuditOutboxToStayEmpty(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	f.exec(`INSERT INTO elitea_runtime.security_audit_outbox (stored_at) VALUES (now())`) // stored, not exported
	b := upgrade.DrainBounds{AuditBound: 15 * time.Minute, AuditQuiet: 30 * time.Second, CountersBound: 5 * time.Minute}
	f.onSleep = func(n int) {
		switch n {
		case 2: // the relay exports it
			f.exec(`UPDATE elitea_runtime.security_audit_outbox SET exported_at = now()`)
		case 5: // a new event comes: the quiet time starts again
			f.exec(`INSERT INTO elitea_runtime.security_audit_outbox (stored_at) VALUES (now())`)
		case 6:
			f.exec(`UPDATE elitea_runtime.security_audit_outbox SET exported_at = now()`)
		}
	}
	start := f.clock.Now()
	require.NoError(t, f.d.Settle(ctx, f.env, b))
	// Clean from the sixth pause (30 s), and then 30 s in a row.
	require.GreaterOrEqual(t, f.clock.Now().Sub(start), 60*time.Second)
	require.Zero(t, f.sessions())
}

// An audit that stays behind is a refusal, because only a person can repair or
// remove a dead sink; nothing has changed, so the run returns.
func TestSettleRefusesWhenTheAuditStaysBehind(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	f.exec(`INSERT INTO elitea_runtime.security_audit_outbox (stored_at) VALUES (NULL)`)
	b := upgrade.DrainBounds{AuditBound: time.Minute, AuditQuiet: 30 * time.Second, CountersBound: time.Minute}
	err := f.d.Settle(ctx, f.env, b)
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.ErrorIs(t, err, upgrade.ErrWaitBound)
	require.Contains(t, err.Error(), "not stored yet")
	require.Zero(t, f.sessions())
}

// fakeCounters is the counter stream in memory, with the purge.
type fakeCounterStream struct {
	mu     sync.Mutex
	totals map[string]int64
}

func (c *fakeCounterStream) List(context.Context) ([]guidswitch.BudgetCounter, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []guidswitch.BudgetCounter
	for s, v := range c.totals {
		out = append(out, guidswitch.BudgetCounter{Subject: s, Total: v})
	}
	return out, nil
}
func (c *fakeCounterStream) Total(_ context.Context, s string) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.totals[s]
	return v, ok, nil
}
func (c *fakeCounterStream) Add(context.Context, string, string, int64) error { return nil }
func (c *fakeCounterStream) Purge(_ context.Context, s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.totals, s)
	return nil
}

const (
	counterSubject = "gateway.budget.counter.project.7.1767225600"
	newGUID        = "11111111-1111-4111-8111-111111111111"
)

// A counter above its ledger row is spend that the scheduler has not written yet.
// Settle waits for it, with the scheduler still running, and gives up at its bound.
func TestSettleWaitsForTheBudgetCountersToReachTheLedger(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	f.exec(`INSERT INTO gateway.llm_budget_accumulators VALUES ('project', '7', to_timestamp(1767225600), 1.5)`)
	stream := &fakeCounterStream{totals: map[string]int64{counterSubject: 2_500_000_000}} // 2.5 USD, the ledger has 1.5
	f.d.counters = func() (guidswitch.BudgetCounters, func(), error) { return stream, func() {}, nil }
	b := upgrade.DrainBounds{AuditBound: time.Minute, AuditQuiet: 0, CountersBound: 5 * time.Minute}
	f.onSleep = func(n int) {
		if n == 3 { // the scheduler writes the delta
			f.exec(`UPDATE gateway.llm_budget_accumulators SET accumulated_cost = 2.5`)
		}
	}
	require.NoError(t, f.d.Settle(ctx, f.env, b))
	require.Equal(t, 3, f.sleeps)

	// The scheduler never catches up: the bound runs out, and it is an error and not a refusal.
	f.exec(`UPDATE gateway.llm_budget_accumulators SET accumulated_cost = 0.5`)
	f.onSleep = nil
	err := f.d.Settle(ctx, f.env, b)
	require.ErrorIs(t, err, upgrade.ErrWaitBound)
	require.NotErrorIs(t, err, upgrade.ErrRefused)
	require.Contains(t, err.Error(), "above the ledger")
	require.Zero(t, f.sessions())
}

func TestTheCountersOfTheNewFormGoAndTheOldOnesStay(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	stream := &fakeCounterStream{totals: map[string]int64{
		counterSubject: 5,
		"gateway.budget.counter.project." + newGUID + ".1767225600": 5,
	}}
	f.d.counters = func() (guidswitch.BudgetCounters, func(), error) { return stream, func() {}, nil }
	require.NoError(t, f.d.PurgeCounters(ctx, f.env))
	require.Equal(t, map[string]int64{counterSubject: 5}, stream.totals)
	require.NoError(t, f.d.PurgeCounters(ctx, f.env), "twice is safe")
}

type fakeStreams struct{ purged int64 }

func (s *fakeStreams) Pending(context.Context) (int64, error) { return 4, nil }
func (s *fakeStreams) Purge(context.Context) (int64, error)   { s.purged += 4; return 4, nil }

type readOnlyStreams struct{}

func (readOnlyStreams) Pending(context.Context) (int64, error) { return 0, nil }

func TestTheCommandStreamsArePurgedAfterTheSwap(t *testing.T) {
	ctx := context.Background()
	f := newDrainFixture(t)
	require.NoError(t, f.d.PurgeStreams(ctx, f.env), "no command stream is configured")
	s := &fakeStreams{}
	f.d.streams = func() (guidswitch.CommandStreams, func(), error) { return s, func() {}, nil }
	require.NoError(t, f.d.PurgeStreams(ctx, f.env))
	require.EqualValues(t, 4, s.purged)
	f.d.streams = func() (guidswitch.CommandStreams, func(), error) { return readOnlyStreams{}, func() {}, nil }
	require.Error(t, f.d.PurgeStreams(ctx, f.env), "a stream that cannot be purged is an error and not a pass")
	f.d.streams = func() (guidswitch.CommandStreams, func(), error) { return nil, func() {}, fmt.Errorf("NATS is down") }
	require.Error(t, f.d.PurgeStreams(ctx, f.env))
}
