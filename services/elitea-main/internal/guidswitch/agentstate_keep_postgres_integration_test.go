package guidswitch_test

// Migration 0020 of the agent-state history gives the project columns the type
// uuid. It empties the seven session tables, which the ADR allows, and never the
// five sandbox tables: their receipts are converted in place by the upgrade.

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const projectColumnsMigration = "0020_project_guid_columns.sql"

// oldAgentStateFiles is the history of the old release: the agent-state files
// without the one that gives the columns the type uuid.
func oldAgentStateFiles(t *testing.T) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	entries, err := fs.ReadDir(platformmigrations.Files, "agentstate")
	require.NoError(t, err)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), projectColumnsMigration) {
			continue
		}
		text, err := fs.ReadFile(platformmigrations.Files, "agentstate/"+e.Name())
		require.NoError(t, err)
		out["agentstate/"+e.Name()] = &fstest.MapFile{Data: text}
	}
	return out
}

func projectColumnsSQL(t *testing.T) string {
	t.Helper()
	text, err := fs.ReadFile(platformmigrations.Files, "agentstate/"+projectColumnsMigration)
	require.NoError(t, err)
	return string(text)
}

// The sessions go and the receipts stay, with their numbers, to be converted.
func TestTheProjectColumnsMigrationKeepsTheSandboxReceipts(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, agent, sandboxRows)
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.agent_sessions`))

	exec(t, agent, projectColumnsSQL(t))

	require.Zero(t, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.agent_sessions`), "a session starts again from the chat")
	require.Zero(t, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.agent_session_writers`))
	require.Equal(t, 3, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs`))
	require.Equal(t, 2, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_dispatches`))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_run_failure_details`))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_skill_outputs`))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.rust_compiled_snapshots`))
	types := agentColumnTypes(t, agent)
	require.Contains(t, types, "agent_sessions.projection_project_id:uuid", "the sessions have the new type")
	require.Contains(t, types, "sandbox_jobs.project_id:integer", "the receipts keep their numbers until the upgrade converts them")

	// The migration is safe to run again, and the upgrade then converts the receipts
	// and keeps the rows of the projects that exist.
	exec(t, agent, projectColumnsSQL(t))
	require.Equal(t, 3, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs`))
	guid1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, runtimeOptions(pool, agent)))
	require.NotContains(t, agentColumnTypes(t, agent), ":integer")
	require.Equal(t, 2, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs`), "the job of a project that is gone is removed")
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs WHERE tenant_id = $1 AND project_id = $1::uuid`, guid1))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_skill_outputs WHERE tenant_id = $1`, guid1))
}

// With no receipt, a fresh install has the new types in all twelve tables, and the
// keys between the sandbox tables are back.
func TestTheProjectColumnsMigrationOnANewInstall(t *testing.T) {
	_, agent, _, _ := runtimeDatabases(t)
	exec(t, agent, projectColumnsSQL(t))
	types := agentColumnTypes(t, agent)
	require.NotContains(t, types, ":integer")
	require.Contains(t, types, "sandbox_jobs.project_id:uuid")
	require.Contains(t, types, "rust_compiled_snapshots.project_id:uuid")
	require.Equal(t, 2, scalar[int](t, agent, `SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND confrelid = 'elitea_runtime.sandbox_jobs'::regclass`), "the keys to the jobs came back")
	_, err := agent.Exec(context.Background(), `INSERT INTO elitea_runtime.sandbox_jobs (tenant_id, project_id, job_key, request_digest) VALUES ('0', '00000000-0000-0000-0000-000000000000', decode(repeat('05', 32), 'hex'), decode(repeat('aa', 32), 'hex'))`)
	require.Error(t, err, "the check on the project came back")
}
