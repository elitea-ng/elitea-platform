package guidswitch_test

// These tests run the steps for queues, open runs, sessions and rule counters on
// a database of the real migrations (shared and project) and on a second
// database of the real agent-state migrations.

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"os"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

type streamCount int64

func (s streamCount) Pending(context.Context) (int64, error) { return int64(s), nil }

// runtimeDatabases builds the main database and the agent-state database from
// the real migrations, with the rows the steps act on.
func runtimeDatabases(t *testing.T) (main, agent *pgxpool.Pool, mainName, agentName string) {
	t.Helper()
	ctx := context.Background()
	main, mainName = newEmptyDatabase(t)
	exec(t, main, bootstrapschema.Initial)
	runner := migrate.New(main, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, main, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, main, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []int64{1, 2} {
		require.NoError(t, runner.ApplyTenant(ctx, id))
	}
	exec(t, main, realRows)
	// One run that is open (exec-1, from realRows), one that is paused, one that has ended.
	exec(t, main, `
INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state)
SELECT 'exec-paused', 1, 'cmd2', '1', 2, 1, '1', 'p', capability_id, capability_version, input_bundle_id, request_digest, '2/1/1', 'k2', 'RUNNING', 'SUSPENDED'
  FROM elitea_runtime.execution_jobs WHERE execution_id = 'exec-1';
INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state)
SELECT 'exec-done', 1, 'cmd3', '1', 2, 1, '1', 'p', capability_id, capability_version, input_bundle_id, request_digest, '2/1/1', 'k3', 'RUNNING', 'RUNNING'
  FROM elitea_runtime.execution_jobs WHERE execution_id = 'exec-1';
INSERT INTO elitea_runtime.security_signal_counters (rule_id, group_key, member_id, project_id, first_seen, last_seen, event_id)
VALUES ('r', repeat('a', 64), 'm1', 1, now(), now(), gen_random_uuid()), ('r', repeat('b', 64), 'm2', 0, now(), now(), gen_random_uuid());`)
	exec(t, main, `UPDATE elitea_runtime.execution_jobs SET state = 'SUCCEEDED' WHERE execution_id = 'exec-done'`)

	agent, agentName = newEmptyDatabase(t)
	require.NoError(t, migrate.New(agent, platformmigrations.Files).ApplyAgentState(ctx))
	exec(t, agent, `
INSERT INTO elitea_runtime.agent_session_writers (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch, writer_claimed_at)
VALUES ('1', 1, 1, 'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('00', 32), 'hex'), 't', 'a', 'u', 's', 'c', 'e', 1, 1, 1, now());
INSERT INTO elitea_runtime.agent_sessions (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id)
VALUES ('1', 1, 1, 'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('00', 32), 'hex'), 't', 'a', 'u', 's');`)
	return main, agent, mainName, agentName
}

func TestQueuesDrainedReadsTheOutboxAndTheStreams(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	require.NoError(t, guidswitch.QueuesDrained(ctx, pool, nil), "no command waits yet")

	exec(t, pool, `INSERT INTO elitea_runtime.command_outbox (outbox_id, execution_id, generation, stream_name, resource_class, isolation_class, priority, deadline, limits_revision)
VALUES ('o1', 'exec-1', 1, 's', 'r', 'i', 1, now() + interval '1 hour', 'l')`)
	err := guidswitch.QueuesDrained(ctx, pool, nil)
	require.ErrorIs(t, err, guidswitch.ErrCommandsPending)
	require.Contains(t, err.Error(), "1 commands")

	// A command of a run that was cancelled is never delivered.
	exec(t, pool, `UPDATE elitea_runtime.execution_jobs SET desired_state = 'CANCELLED' WHERE execution_id = 'exec-1'`)
	require.NoError(t, guidswitch.QueuesDrained(ctx, pool, nil))

	require.NoError(t, guidswitch.QueuesDrained(ctx, pool, streamCount(0)))
	require.ErrorIs(t, guidswitch.QueuesDrained(ctx, pool, streamCount(3)), guidswitch.ErrCommandsPending)

	// Run refuses to start on such a database, and changes nothing.
	exec(t, pool, `UPDATE elitea_runtime.execution_jobs SET desired_state = 'RUNNING' WHERE execution_id = 'exec-1'`)
	o := runtimeOptions(pool, nil)
	require.ErrorIs(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o), guidswitch.ErrCommandsPending)
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "nothing was started")
}

func runtimeOptions(pool, agent *pgxpool.Pool) guidswitch.Options {
	return guidswitch.Options{
		Confirm: true, Parallel: 4, AllowDeferred: true, NoMappingFile: true,
		Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		Before: guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{AgentState: agent}),
		Preflight: func(ctx context.Context, p *pgxpool.Pool) error {
			return guidswitch.QueuesDrained(ctx, p, nil)
		},
	}
}

func TestRuntimeStepsEndRunsAndEmptyWhatCannotBeConverted(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	o := runtimeOptions(pool, agent)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	states := func() string {
		return scalar[string](t, pool, `SELECT string_agg(execution_id || ':' || desired_state || ':' || COALESCE(cancel_reason, '-'), ',' ORDER BY execution_id) FROM elitea_runtime.execution_jobs`)
	}
	// The open run and the paused one are cancelled; the run that ended is not touched.
	require.Equal(t, "exec-1:CANCELLED:-,exec-done:RUNNING:-,exec-paused:CANCELLED:-", states())
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_counters`))
	for _, table := range []string{"agent_sessions", "agent_session_writers"} {
		require.Zero(t, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.`+table), table)
	}

	// Every column that these steps claim is on the list of columns that the core
	// leaves, and every claim names a column of the list.
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	left := map[string]bool{}
	for _, d := range report.Deferred {
		left[d.Column] = true
	}
	claimed := 0
	for _, step := range o.Before {
		if c, ok := step.(guidswitch.Converter); ok {
			for _, key := range c.Converts() {
				require.True(t, left[key], "%s is claimed and is not a deferred column of the list", key)
				claimed++
			}
		}
	}
	require.Equal(t, 1+7*3, claimed)

	// A second run changes nothing.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, "exec-1:CANCELLED:-,exec-done:RUNNING:-,exec-paused:CANCELLED:-", states())
}

func TestRunsGetTheReasonOfTheOptionWhenTheColumnAcceptsIt(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	o := runtimeOptions(pool, nil)
	o.Before = guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{CancelReason: "execution_suspended"})
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, 2, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE cancel_reason = 'execution_suspended' AND desired_state = 'CANCELLED'`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE cancel_reason IS NULL`), "the run that ended has no reason")
}

/* ── killed in the middle ──────────────────────────────────────────────── */

const (
	runtimeChildMain  = "GUIDSWITCH_RUNTIME_CHILD_MAIN_URL"
	runtimeChildAgent = "GUIDSWITCH_RUNTIME_CHILD_AGENT_URL"
)

// TestRuntimeChild is the command that the next test kills.
func TestRuntimeChild(t *testing.T) {
	mainURL := os.Getenv(runtimeChildMain)
	if mainURL == "" {
		t.Skip("started by TestRuntimeStepsAreKilledInTheMiddleAndContinue")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, mainURL)
	require.NoError(t, err)
	agent, err := pgxpool.New(ctx, os.Getenv(runtimeChildAgent))
	require.NoError(t, err)
	o := runtimeOptions(pool, agent)
	o.Parallel = 1
	killAt := os.Getenv(killAtEnv)
	o.BeforeCommit = func(step, unit string) {
		if step+" "+unit == killAt {
			fmt.Println("STALLED")
			_ = os.Stdout.Sync()
			time.Sleep(time.Hour)
		}
	}
	t.Fatal(guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
}

func TestRuntimeStepsAreKilledInTheMiddleAndContinue(t *testing.T) {
	for _, killAt := range []string{"signal-counters empty", "runs cancel", "agent-sessions delete"} {
		t.Run(killAt, func(t *testing.T) {
			pool, agent, mainName, agentName := runtimeDatabases(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			withName := func(name string) string {
				parsed, err := url.Parse(adminURL(t))
				require.NoError(t, err)
				parsed.Path = "/" + name
				return parsed.String()
			}
			child := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestRuntimeChild$", "-test.count=1")
			child.Env = append(os.Environ(), runtimeChildMain+"="+withName(mainName), runtimeChildAgent+"="+withName(agentName), killAtEnv+"="+killAt)
			stdout, err := child.StdoutPipe()
			require.NoError(t, err)
			var childErr strings.Builder
			child.Stderr = &childErr
			require.NoError(t, child.Start())
			stalled := false
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				if scanner.Text() == "STALLED" {
					stalled = true
					break
				}
			}
			require.True(t, stalled, "the command did not reach %s: %s", killAt, childErr.String())
			require.NoError(t, child.Process.Kill())
			_ = child.Wait()

			// The unit that was open is not recorded, and what it did in the main
			// database is rolled back.
			recorded := map[string]bool{}
			progress, err := guidswitch.ReadProgress(ctx, pool)
			require.NoError(t, err)
			for _, p := range progress {
				recorded[p.Step+" "+p.Unit] = true
			}
			require.False(t, recorded[killAt])
			open := func() int {
				return scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE desired_state <> 'CANCELLED' AND state <> 'SUCCEEDED'`)
			}
			counters := func() int {
				return scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_counters`)
			}
			switch killAt {
			case "signal-counters empty":
				require.Equal(t, 2, counters(), "the delete was rolled back")
				require.Equal(t, 2, open())
			case "runs cancel":
				require.Zero(t, counters(), "the earlier unit stays")
				require.Equal(t, 2, open(), "the cancel was rolled back")
			case "agent-sessions delete":
				require.Zero(t, open())
				// The other database has no part in the transaction, so the delete stays.
				require.Zero(t, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.agent_sessions`))
			}

			// The same command goes on with the finished units skipped.
			resumed := map[string]bool{}
			o := runtimeOptions(pool, agent)
			o.BeforeCommit = func(step, unit string) { resumed[step+" "+unit] = true }
			require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
			for key := range recorded {
				require.False(t, resumed[key], "%s ran again", key)
			}
			require.True(t, resumed[killAt])
			require.Zero(t, open())
			require.Zero(t, counters())
			require.Zero(t, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.agent_session_writers`))
			require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE state = 'SUCCEEDED' AND desired_state = 'RUNNING'`), "the run that ended is untouched")
		})
	}
}
