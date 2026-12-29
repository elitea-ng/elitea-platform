package guidswitch_test

// The check and the conversion on a database with many runs and many projects.
// TestCheckDoesNotGrowWithTheSquareOfTheRuns runs always, on a few thousand runs.
// TestScaleOfTheUpgrade is the full-size measurement; it runs only when
// ELITEA_SCALE_PROJECTS is set (ELITEA_SCALE_RUNS gives the runs), and logs the
// time of each step.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const applicationIDColumn = "shared elitea_runtime.agent_execution_jobs.application_id"

// seedRuns adds the runs: each one has a project, and an agent of that project
// (number 1, which every seeded project has) except the last orphans, whose agent
// does not exist.
func seedRuns(t *testing.T, pool *pgxpool.Pool, runs, projects, orphans int) {
	t.Helper()
	exec(t, pool, `
INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
  VALUES ('bundle', '1', 'application/x-protobuf', 1, decode(repeat('00', 32), 'hex'), 1, '\x00', 'u');
INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
  VALUES ('bundle', 'e', '1', 'request', 'application/json', decode(repeat('00', 32), 'hex'), 1, 'inline', 'internal', 'agent', '\x00')`)
	exec(t, pool, `
INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state)
SELECT 'run-' || g, 1, 'cmd-' || g, p::text, p, p, '1', 'p', 'agent.execute.application.v1', '1', 'bundle', decode(repeat('00', 32), 'hex'), p || '/' || p || '/1', 'k' || g, 'SUCCEEDED'
  FROM (SELECT g, 1 + (g % $1::int) AS p FROM generate_series(1, $2::int) AS g) AS s`, projects, runs)
	exec(t, pool, `
INSERT INTO elitea_runtime.agent_execution_jobs (execution_id, generation, capability_id, input_bundle_id, request_entry_id, client_stream_id, client_message_id, client_execution_generation, sio_event, application_id)
SELECT 'run-' || g, 1, 'agent.execute.application.v1', 'bundle', 'e', 's' || g, 'm' || g, '1', 'chat_predict', CASE WHEN g > $1::int - $2::int THEN 77 ELSE 1 END
  FROM generate_series(1, $1::int) AS g`, runs, orphans)
}

// readOnlyPool opens the database of pool again, read only. It copies the settings of
// the pool: its connection string names the database of the server, not this one.
func readOnlyPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	readOnly, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(readOnly.Close)
	const name = "SELECT current_database()"
	require.Equal(t, scalar[string](t, pool, name), scalar[string](t, readOnly, name))
	return readOnly
}

func TestCheckDoesNotGrowWithTheSquareOfTheRuns(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1);
INSERT INTO p_2.applications (name, owner_id) VALUES ('b1', 1)`)
	const runs, orphans = 6000, 5
	seedRuns(t, pool, runs, 2, orphans)

	// The scope of a run is read from the table of runs. Read once per row it is
	// runs * runs comparisons for each project and column: minutes on this seed.
	// Read once it is a second.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err, "the check did not finish in 30 s on %d runs", runs)
	t.Logf("check of %d runs: %s", runs, time.Since(start))
	require.Empty(t, report.Problems)
	var found int64
	for _, o := range report.Orphans {
		if o.Column == applicationIDColumn {
			found = o.Count
		}
	}
	require.EqualValues(t, orphans, found, "the runs whose agent does not exist, counted in the project of each run")

	// The live check reads the same rows.
	readOnly := readOnlyPool(t, pool)
	start = time.Now()
	result, err := guidswitch.CheckLive(ctx, readOnly, platformmigrations.IDColumns, guidswitch.DefaultRules(), tenantCanon(t), time.Minute)
	require.NoError(t, err)
	t.Logf("live check of %d runs: %s", runs, time.Since(start))
	require.Empty(t, result.Problems)
	t.Logf("not proven: %v", result.NotProven)
}

// stepClock records the time between the "step finished" records of a run.
type stepClock struct {
	mu    sync.Mutex
	last  time.Time
	steps []string
}

func (c *stepClock) Enabled(context.Context, slog.Level) bool { return true }
func (c *stepClock) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *stepClock) WithGroup(string) slog.Handler            { return c }
func (c *stepClock) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "guidswitch: step finished" {
		return nil
	}
	var step string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "step" {
			step = a.Value.String()
		}
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.steps = append(c.steps, fmt.Sprintf("%s %s", step, now.Sub(c.last).Round(time.Millisecond)))
	c.last = now
	return nil
}

func envInt(name string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return fallback
}

func TestScaleOfTheUpgrade(t *testing.T) {
	if os.Getenv("ELITEA_SCALE_PROJECTS") == "" {
		t.Skip("ELITEA_SCALE_PROJECTS is not set")
	}
	projects, runs := envInt("ELITEA_SCALE_PROJECTS", 1000), envInt("ELITEA_SCALE_RUNS", 50000)
	ctx := context.Background()
	pool := realDatabase(t)
	timed := func(what string, fn func()) time.Duration {
		start := time.Now()
		fn()
		d := time.Since(start).Round(time.Millisecond)
		t.Logf("SCALE %s: %s", what, d)
		return d
	}

	timed(fmt.Sprintf("seed %d projects", projects), func() {
		exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) SELECT g, 'p' || g, 1, true FROM generate_series(3, $1::int) AS g`, projects)
		runner := migrate.New(pool, platformmigrations.Files)
		work := make(chan int)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var failed error
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for n := range work {
					_, err := pool.Exec(ctx, fmt.Sprintf(`SELECT create_tenant_schema('p_%d')`, n))
					if err == nil {
						err = runner.ApplyTenantProject(ctx, strconv.Itoa(n))
					}
					if err != nil {
						mu.Lock()
						failed = err
						mu.Unlock()
					}
				}
			}()
		}
		for n := 3; n <= projects; n++ {
			work <- n
		}
		close(work)
		wg.Wait()
		require.NoError(t, failed)
	})
	timed("seed rows", func() {
		// One transaction for each project: one over all of them runs out of locks.
		for n := 1; n <= projects; n++ {
			exec(t, pool, fmt.Sprintf(`
INSERT INTO p_%[1]d.applications (name, owner_id) SELECT 'a' || g, 1 FROM generate_series(1, 20) AS g;
INSERT INTO p_%[1]d.application_versions (application_id, name, author_id) SELECT g, 'v' || g, 1 FROM generate_series(1, 20) AS g;
INSERT INTO p_%[1]d.elitea_tools (name, type, owner_id, author_id) SELECT 't' || g, 'x', 1, 1 FROM generate_series(1, 5) AS g;
INSERT INTO p_%[1]d.chat_conversations (name, author_id) SELECT 'c' || g, 1 FROM generate_series(1, 10) AS g;
INSERT INTO p_%[1]d.social_pins (entity_name, entity_id, user_id) SELECT 'application', g, 1 FROM generate_series(1, 10) AS g`, n))
		}
		seedRuns(t, pool, runs, projects, 20)
		exec(t, pool, `ANALYZE`)
	})
	t.Logf("SCALE catalog: %d tables", scalar[int](t, pool, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r' AND n.nspname ~ '^p_'`))

	limit := time.Duration(envInt("ELITEA_SCALE_CHECK_SECONDS", 1200)) * time.Second
	timed("check (strict, the preflight of the copy)", func() {
		cctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		report, err := guidswitch.Check(cctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
		if cctx.Err() != nil {
			t.Logf("SCALE check did not finish in %s", limit)
			return
		}
		require.NoError(t, err)
		t.Logf("SCALE check: %d problems, %d orphans", len(report.Problems), len(report.Orphans))
	})
	timed("check live (read only)", func() {
		readOnly := readOnlyPool(t, pool)
		cctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		result, err := guidswitch.CheckLive(cctx, readOnly, platformmigrations.IDColumns, guidswitch.DefaultRules(), tenantCanon(t), 5*time.Minute)
		if cctx.Err() != nil {
			t.Logf("SCALE live check did not finish in %s", limit)
			return
		}
		require.NoError(t, err)
		t.Logf("SCALE live check: %d problems, %d not proven", len(result.Problems), len(result.NotProven))
		for _, line := range result.NotProven {
			t.Logf("SCALE not proven: %s", line)
		}
	})
	var before guidswitch.RowCounts
	timed("row counts", func() {
		var err error
		before, err = guidswitch.CountRows(ctx, pool)
		require.NoError(t, err)
	})
	timed("catalog signature", func() {
		_, err := guidswitch.ReadSignature(ctx, pool)
		require.NoError(t, err)
	})

	clock := &stepClock{last: time.Now()}
	options := guidswitch.Options{Confirm: true, Parallel: 8, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), Log: slog.New(clock)}
	timed("conversion (all steps of the core)", func() {
		require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))
	})
	for _, s := range clock.steps {
		t.Logf("SCALE step %s", s)
	}
	timed("row counts after", func() {
		after, err := guidswitch.CountRows(ctx, pool)
		require.NoError(t, err)
		t.Logf("SCALE tables %d -> %d", len(before), len(after))
	})
	timed("catalog signature after", func() {
		_, err := guidswitch.ReadSignature(ctx, pool)
		require.NoError(t, err)
	})
}
