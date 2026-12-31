package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	duplicateIndexMigration = "agentstate/0023_drop_duplicate_descending_indexes.sql"
	checkpointOrderIndex    = "agent_graph_checkpoints_thread_order_idx"
	eventOrderIndex         = "agent_session_events_order_idx"
)

// agentStateAtHead is an isolated agent-state database with the whole history
// applied, so the two duplicate indexes are gone; a test puts them back when it
// needs the state before the migration.
func agentStateAtHead(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_AGENTSTATE_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_AGENTSTATE_TEST_DATABASE_URL to run the agentstate index tests")
	}
	ctx := context.Background()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	require.NoError(t, err)
	databaseName := fmt.Sprintf("elitea_agentstate_indexes_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{databaseName}.Sanitize())
	require.NoError(t, err)
	stateConfig := adminConfig.Copy()
	stateConfig.ConnConfig.Database = databaseName
	statePool, err := pgxpool.NewWithConfig(ctx, stateConfig)
	require.NoError(t, err)
	t.Cleanup(func() {
		statePool.Close()
		_, dropErr := adminPool.Exec(
			context.Background(),
			"DROP DATABASE "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)",
		)
		adminPool.Close()
		if dropErr != nil {
			t.Errorf("drop isolated agentstate database: %v", dropErr)
		}
	})
	require.NoError(t, New(statePool, platformmigrations.Files).ApplyAgentState(ctx))
	return ctx, statePool
}

func migrationSQL(t *testing.T) string {
	t.Helper()
	text, err := platformmigrations.Files.ReadFile(duplicateIndexMigration)
	require.NoError(t, err)
	return string(text)
}

func indexExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = 'elitea_runtime' AND indexname = $1)`,
		name).Scan(&exists))
	return exists
}

// putTheDuplicatesBack creates the two indexes as agentstate 0001 and 0002 did.
func putTheDuplicatesBack(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `
CREATE INDEX `+checkpointOrderIndex+`
    ON elitea_runtime.agent_graph_checkpoints (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        checkpoint_family, definition_digest, thread_id, save_ordinal DESC
    );
CREATE INDEX `+eventOrderIndex+`
    ON elitea_runtime.agent_session_events (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        session_family, definition_digest, thread_id, app_name, user_id,
        session_id, event_ordinal DESC
    )`)
	require.NoError(t, err)
}

// uniqueIndexOf is the index behind the table's UNIQUE constraint.
func uniqueIndexOf(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string) string {
	t.Helper()
	var name string
	require.NoError(t, pool.QueryRow(ctx, `
SELECT index_class.relname
FROM pg_constraint constraint_row
JOIN pg_class table_class ON table_class.oid = constraint_row.conrelid
JOIN pg_namespace namespace ON namespace.oid = table_class.relnamespace
JOIN pg_class index_class ON index_class.oid = constraint_row.conindid
WHERE namespace.nspname = 'elitea_runtime' AND table_class.relname = $1 AND constraint_row.contype = 'u'`,
		table).Scan(&name))
	return name
}

func TestAgentStateDuplicateIndexesAreDroppedAndTheUniqueConstraintsStay(t *testing.T) {
	ctx, pool := agentStateAtHead(t)
	require.False(t, indexExists(t, ctx, pool, checkpointOrderIndex))
	require.False(t, indexExists(t, ctx, pool, eventOrderIndex))
	require.NotEmpty(t, uniqueIndexOf(t, ctx, pool, "agent_graph_checkpoints"))
	require.NotEmpty(t, uniqueIndexOf(t, ctx, pool, "agent_session_events"))

	// Running the file again changes nothing, and from the state before it the
	// file drops both again.
	_, err := pool.Exec(ctx, migrationSQL(t))
	require.NoError(t, err)
	putTheDuplicatesBack(t, ctx, pool)
	require.True(t, indexExists(t, ctx, pool, checkpointOrderIndex))
	require.True(t, indexExists(t, ctx, pool, eventOrderIndex))
	_, err = pool.Exec(ctx, migrationSQL(t))
	require.NoError(t, err)
	require.False(t, indexExists(t, ctx, pool, checkpointOrderIndex))
	require.False(t, indexExists(t, ctx, pool, eventOrderIndex))
	require.NotEmpty(t, uniqueIndexOf(t, ctx, pool, "agent_graph_checkpoints"))
	require.NotEmpty(t, uniqueIndexOf(t, ctx, pool, "agent_session_events"))
}

func TestAgentStateDuplicateIndexMigrationStopsOnALockTimeoutAndLeavesBothIndexes(t *testing.T) {
	ctx, pool := agentStateAtHead(t)
	putTheDuplicatesBack(t, ctx, pool)

	// A transaction that reads the checkpoint table holds a lock that the drop
	// has to wait for.
	holder, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = holder.Exec(ctx, "LOCK TABLE elitea_runtime.agent_graph_checkpoints IN ACCESS SHARE MODE")
	require.NoError(t, err)

	started := time.Now()
	_, err = pool.Exec(ctx, migrationSQL(t))
	waited := time.Since(started)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "55P03", pgErr.Code, "lock_not_available: %v", err)
	require.GreaterOrEqual(t, waited, 4*time.Second, "the drop waits for the lock")
	require.Less(t, waited, 15*time.Second, "and gives up at the lock timeout")
	require.True(t, indexExists(t, ctx, pool, checkpointOrderIndex))
	require.True(t, indexExists(t, ctx, pool, eventOrderIndex), "a stopped migration changes nothing")

	require.NoError(t, holder.Rollback(ctx))
	_, err = pool.Exec(ctx, migrationSQL(t))
	require.NoError(t, err)
	require.False(t, indexExists(t, ctx, pool, checkpointOrderIndex))
	require.False(t, indexExists(t, ctx, pool, eventOrderIndex))
}

const (
	planScope = `tenant_id = 't'
  AND resource_project_id = '11111111-1111-1111-1111-111111111111'
  AND projection_project_id = '22222222-2222-2222-2222-222222222222'
  AND capability_id = 'agent.execute.application.v1'`
	checkpointScope = planScope + `
  AND checkpoint_family = 'adk-graph.2.0.0.v1'
  AND definition_digest = decode(repeat('11', 32), 'hex')
  AND thread_id = 'thread-77'`
	sessionScope = planScope + `
  AND session_family = 'adk-session.2.0.0.v1'
  AND definition_digest = decode(repeat('11', 32), 'hex')
  AND thread_id = 'thread-1' AND app_name = 'app' AND user_id = 'user' AND session_id = 'session-7'`
)

// loadPlanRows writes 1,000 checkpoint threads of 20 checkpoints and 20
// sessions of 1,000 events, through the writer and session rows the foreign
// keys need.
func loadPlanRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.agent_graph_checkpoint_writers
 (tenant_id, resource_project_id, projection_project_id, capability_id, checkpoint_family, definition_digest,
  thread_id, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch, writer_claimed_at)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-graph.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'thread-' || g, 'c', 'e', 1, 1, 1, now()
FROM generate_series(1, 1000) g;
INSERT INTO elitea_runtime.agent_graph_checkpoints
 (tenant_id, resource_project_id, projection_project_id, capability_id, checkpoint_family, definition_digest,
  thread_id, checkpoint_id, state, step, pending_nodes, metadata, created_at, created_at_rfc3339, attempts,
  child_ledger, save_ordinal, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-graph.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'thread-' || t, 'cp-' || t || '-' || o, '{"k":"v"}', o, '[]', '{}', now(), '2026-12-30T00:00:00.000000Z',
       '{}', '{}', o, 'c', 'e', 1, 1, 1
FROM generate_series(1, 1000) t, generate_series(1, 20) o;
INSERT INTO elitea_runtime.agent_session_writers
 (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest,
  thread_id, app_name, user_id, session_id, writer_claim_id, writer_execution_id, writer_generation,
  writer_claim_attempt, writer_lease_epoch, writer_claimed_at)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'thread-1', 'app', 'user', 'session-' || g, 'c', 'e', 1, 1, 1, now()
FROM generate_series(1, 20) g;
INSERT INTO elitea_runtime.agent_sessions
 (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest,
  thread_id, app_name, user_id, session_id, state, created_at, updated_at)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'thread-1', 'app', 'user', 'session-' || g, '{}', now(), now()
FROM generate_series(1, 20) g;
INSERT INTO elitea_runtime.agent_session_events
 (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest,
  thread_id, app_name, user_id, session_id, event_id, event_ordinal, event_timestamp, event_payload,
  writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-session.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'thread-1', 'app', 'user', 'session-' || g, 'ev-' || g || '-' || o, o, now(), '{"a":1}',
       'c', 'e', 1, 1, 1
FROM generate_series(1, 20) g, generate_series(1, 1000) o;
ANALYZE elitea_runtime.agent_graph_checkpoints;
ANALYZE elitea_runtime.agent_session_events`)
	require.NoError(t, err)
}

// The statements the worker sends: the latest checkpoint, the checkpoints
// newest first, and the events of a session in order, both ways.
func planQueries() map[string]string {
	checkpointColumns := "SELECT checkpoint_id, state FROM elitea_runtime.agent_graph_checkpoints WHERE "
	eventColumns := "SELECT event_payload FROM elitea_runtime.agent_session_events WHERE "
	return map[string]string{
		"latest checkpoint": checkpointColumns + checkpointScope + " ORDER BY save_ordinal DESC LIMIT 1",
		"checkpoint list":   checkpointColumns + checkpointScope + " ORDER BY save_ordinal DESC",
		// The fan-out resume reads the newest checkpoint of many threads at once,
		// one backwards index probe per thread and no sort of the wide rows.
		"child batch": `SELECT c.checkpoint_id, c.state
FROM unnest(ARRAY['thread-3', 'thread-77', 'thread-500']) AS wanted(thread_id)
CROSS JOIN LATERAL (
    SELECT checkpoint_id, state FROM elitea_runtime.agent_graph_checkpoints
    WHERE ` + planScope + `
      AND checkpoint_family = 'adk-graph.2.0.0.v1'
      AND definition_digest = decode(repeat('11', 32), 'hex')
      AND thread_id = wanted.thread_id
    ORDER BY save_ordinal DESC LIMIT 1
) AS c`,
		"session read":   eventColumns + sessionScope + " ORDER BY event_ordinal",
		"session newest": eventColumns + sessionScope + " ORDER BY event_ordinal DESC LIMIT 100",
	}
}

func TestAgentStateQueriesUseTheUniqueIndexesWithoutTheDuplicates(t *testing.T) {
	ctx, pool := agentStateAtHead(t)
	loadPlanRows(t, ctx, pool)
	unique := map[string]string{
		"latest checkpoint": uniqueIndexOf(t, ctx, pool, "agent_graph_checkpoints"),
		"checkpoint list":   uniqueIndexOf(t, ctx, pool, "agent_graph_checkpoints"),
		"child batch":       uniqueIndexOf(t, ctx, pool, "agent_graph_checkpoints"),
		"session read":      uniqueIndexOf(t, ctx, pool, "agent_session_events"),
		"session newest":    uniqueIndexOf(t, ctx, pool, "agent_session_events"),
	}
	for name, query := range planQueries() {
		var plan string
		require.NoError(t, pool.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+query).Scan(&plan), name)
		t.Logf("plan of the %s query: %s", name, plan)
		require.Contains(t, plan, `"Index Name": "`+unique[name]+`"`, name)
		require.NotContains(t, plan, "Seq Scan", name)
		// A read of the whole session takes every row anyway, and the planner may
		// sort them; the other queries stop early or carry wide rows.
		if name != "session read" {
			require.NotContains(t, plan, `"Node Type": "Sort"`, name)
		}
	}
}

// walRecordsOfInserts is the number of write-ahead log records that one new
// checkpoint row costs, over 100 rows for each of the threads first to last.
//
// It reads the statement's own counter. The position of the server's log is no
// measure for one statement: every other session of the server moves it, and
// the tests of other packages use the same server. Records are counted, not
// bytes, because a page image after a server checkpoint adds bytes to a record
// at a moment the test does not choose.
func walRecordsOfInserts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, first, last int) float64 {
	t.Helper()
	_, err := pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_runtime.agent_graph_checkpoint_writers
 (tenant_id, resource_project_id, projection_project_id, capability_id, checkpoint_family, definition_digest,
  thread_id, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch, writer_claimed_at)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-graph.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'wal-' || g, 'c', 'e', 1, 1, 1, now()
FROM generate_series(%[1]d, %[2]d) g`, first, last))
	require.NoError(t, err)
	var raw []byte
	require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`
EXPLAIN (ANALYZE, WAL, FORMAT JSON)
INSERT INTO elitea_runtime.agent_graph_checkpoints
 (tenant_id, resource_project_id, projection_project_id, capability_id, checkpoint_family, definition_digest,
  thread_id, checkpoint_id, state, step, pending_nodes, metadata, created_at, created_at_rfc3339, attempts,
  child_ledger, save_ordinal, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch)
SELECT 't', '11111111-1111-1111-1111-111111111111', '22222222-2222-2222-2222-222222222222',
       'agent.execute.application.v1', 'adk-graph.2.0.0.v1', decode(repeat('11', 32), 'hex'),
       'wal-' || t, 'cp-' || t || '-' || o, '{"k":"v"}', o, '[]', '{}', now(), '2026-12-30T00:00:00.000000Z',
       '{}', '{}', o, 'c', 'e', 1, 1, 1
FROM generate_series(%[1]d, %[2]d) t, generate_series(1, 100) o`, first, last)).Scan(&raw))
	var plans []struct {
		Plan struct {
			Records float64 `json:"WAL Records"`
		} `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(raw, &plans))
	require.Len(t, plans, 1)
	require.Positive(t, plans[0].Plan.Records)
	return plans[0].Plan.Records / float64((last-first+1)*100)
}

func TestAgentStateDroppingTheDuplicateIndexLowersTheLogWrittenPerCheckpoint(t *testing.T) {
	ctx, pool := agentStateAtHead(t)
	putTheDuplicatesBack(t, ctx, pool)
	with := walRecordsOfInserts(t, ctx, pool, 1, 100)
	_, err := pool.Exec(ctx, migrationSQL(t))
	require.NoError(t, err)
	without := walRecordsOfInserts(t, ctx, pool, 101, 200)
	t.Logf("WAL records per checkpoint: %.2f with the duplicate index, %.2f without it", with, without)
	// One index entry is one record, so a dropped index saves about one per row.
	require.InDelta(t, 1, with-without, 0.2)
}

func TestMigrationTextHasNoConcurrentlyAndAShortLockTimeout(t *testing.T) {
	text := migrationSQL(t)
	require.NotContains(t, strings.ToUpper(text), "CONCURRENTLY")
	require.Contains(t, text, "set_config('lock_timeout', '5s', true)")
}
