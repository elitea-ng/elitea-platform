package guidswitch_test

// The agent-state database after the switch: its project columns are GUIDs, the
// sandbox receipts of existing projects are converted in place, and a session can
// be written for a project that has a GUID.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const sandboxRows = `
INSERT INTO elitea_runtime.sandbox_jobs (tenant_id, project_id, job_key, request_digest)
VALUES ('1', 1, decode(repeat('01', 32), 'hex'), decode(repeat('aa', 32), 'hex')),
       ('2', 2, decode(repeat('02', 32), 'hex'), decode(repeat('aa', 32), 'hex')),
       ('99', 99, decode(repeat('63', 32), 'hex'), decode(repeat('aa', 32), 'hex'));
INSERT INTO elitea_runtime.sandbox_dispatches (tenant_id, project_id, execution_id, generation, activation_id, request_digest, audience)
VALUES ('1', 1, 'e1', 1, decode(repeat('11', 32), 'hex'), decode(repeat('aa', 32), 'hex'), 'a'),
       ('99', 99, 'e9', 1, decode(repeat('12', 32), 'hex'), decode(repeat('aa', 32), 'hex'), 'a');
INSERT INTO elitea_runtime.sandbox_run_failure_details (tenant_id, project_id, execution_id, generation, failure_detail)
VALUES ('2', 2, 'e2', 1, 'boom');
INSERT INTO elitea_runtime.sandbox_skill_outputs (tenant_id, project_id, job_key, request_digest, output_manifest_sha256, file_index, path, sha256, size_bytes, content)
VALUES ('1', 1, decode(repeat('01', 32), 'hex'), decode(repeat('aa', 32), 'hex'), repeat('a', 64), 0, 'out/a', repeat('b', 64), 1, '\x00');
INSERT INTO elitea_runtime.rust_compiled_snapshots (tenant_id, project_id, snapshot_key, descriptor_root, descriptor_json, content_bytes, compilation_job_key, compilation_request_digest, compilation_runtime_id, compilation_lease_epoch, state, expires_at)
VALUES ('1', 1, decode(repeat('21', 32), 'hex'), decode(repeat('22', 32), 'hex'), '\x7b7d', 10, decode(repeat('01', 32), 'hex'), decode(repeat('aa', 32), 'hex'), 'rt', 1, 'publishing', now() + interval '1 day');`

func agentColumnTypes(t *testing.T, agent *pgxpool.Pool) string {
	return scalar[string](t, agent, `
SELECT string_agg(c.relname || '.' || a.attname || ':' || format_type(a.atttypid, a.atttypmod), ',' ORDER BY c.relname, a.attname)
  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
 WHERE c.relnamespace = 'elitea_runtime'::regnamespace AND c.relkind = 'r' AND NOT a.attisdropped
   AND a.attname IN ('resource_project_id', 'projection_project_id', 'project_id')`)
}

func TestTheAgentStateDatabaseHoldsGUIDsAfterTheSwitch(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, agent, sandboxRows)
	guid1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	guid2 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`)

	o := runtimeOptions(pool, agent)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	// Every project column is a uuid, in the sessions and in the sandbox tables.
	types := agentColumnTypes(t, agent)
	require.NotContains(t, types, ":integer")
	require.Contains(t, types, "agent_sessions.projection_project_id:uuid")
	require.Contains(t, types, "sandbox_jobs.project_id:uuid")
	require.Contains(t, types, "rust_compiled_snapshots.project_id:uuid")

	// The receipts of the projects that exist keep their rows and get the GUID, as
	// text in tenant_id; the rows of a project that does not exist are gone.
	require.Equal(t, 2, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs WHERE tenant_id IN ($1, $2) AND project_id::text = tenant_id`, guid1, guid2),
		"the jobs of the two projects are converted in place")
	require.Equal(t, 2, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_jobs`))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_dispatches WHERE tenant_id = $1::text AND project_id = $1::uuid`, guid1))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_dispatches`))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_run_failure_details WHERE tenant_id = $1`, guid2))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.sandbox_skill_outputs WHERE tenant_id = $1::text AND project_id = $1::uuid`, guid1))
	require.Equal(t, 1, scalar[int](t, agent, `SELECT count(*) FROM elitea_runtime.rust_compiled_snapshots WHERE tenant_id = $1::text AND project_id = $1::uuid`, guid1))

	// The foreign keys and the checks came back: "positive" is "not the empty GUID".
	_, err := agent.Exec(ctx, `INSERT INTO elitea_runtime.sandbox_jobs (tenant_id, project_id, job_key, request_digest)
VALUES ('0', '00000000-0000-0000-0000-000000000000', decode(repeat('05', 32), 'hex'), decode(repeat('aa', 32), 'hex'))`)
	require.Error(t, err, "the check on the project came back")
	_, err = agent.Exec(ctx, `DELETE FROM elitea_runtime.sandbox_jobs WHERE project_id = $1::uuid`, guid1)
	require.Error(t, err, "the foreign keys from the snapshots and the outputs came back")

	// A project with a GUID can use sessions: the next turn writes its session.
	_, err = agent.Exec(ctx, `
INSERT INTO elitea_runtime.agent_session_writers (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch, writer_claimed_at)
VALUES ($1::text, $1::uuid, $1::uuid, 'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('00', 32), 'hex'), 't', 'a', 'u', 's', 'c', 'e', 1, 1, 1, now())`, guid1)
	require.NoError(t, err)
	_, err = agent.Exec(ctx, `
INSERT INTO elitea_runtime.agent_sessions (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id)
VALUES ($1::text, $1::uuid, $1::uuid, 'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('00', 32), 'hex'), 't', 'a', 'u', 's')`, guid1)
	require.NoError(t, err)

	// A second run changes nothing.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, types, agentColumnTypes(t, agent))
}

// A project column that is a bigint is not found by the conversion, which looks
// for int4. The unit must fail on it and not pass.
func TestAnAgentStateColumnOfAnotherNumberTypeFailsTheUnit(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, agent, `ALTER TABLE elitea_runtime.sandbox_run_failure_details ALTER COLUMN project_id TYPE bigint`)

	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, runtimeOptions(pool, agent))
	require.Error(t, err)
	require.Contains(t, err.Error(), "sandbox_run_failure_details.project_id is bigint, not uuid")
}
