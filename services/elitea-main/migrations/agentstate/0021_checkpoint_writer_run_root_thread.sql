-- Stamp the owning run root thread on checkpoint writer rows so the durable
-- MAX_CHILD_THREADS (129) count stays exact across concurrent activations,
-- takeovers, and cross-execution continuations without scanning unrelated runs
-- that share a pipeline definition_digest.
--
-- The ledgered runner wraps the file in one transaction, so the ALTER keeps its
-- table lock until the index is built. lock_timeout bounds the wait for that
-- lock (not the scan): a long writer transaction then fails the migration,
-- which runs again at the next start. The column has no default, so no table
-- rewrite. The CHECK is added NOT VALID: every existing row holds NULL, which
-- the CHECK accepts, so validating would only scan the table once more; it
-- binds every new row. Rows written by a worker that predates this file keep
-- NULL until a newer worker activates the thread again (COALESCE); the count
-- of a run that began on an older worker is therefore lower until then.
-- Idempotent. No BEGIN/COMMIT.
SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE elitea_runtime.agent_graph_checkpoint_writers
    ADD COLUMN IF NOT EXISTS run_root_thread_id TEXT;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint con
        JOIN pg_class cls ON cls.oid = con.conrelid
        JOIN pg_namespace ns ON ns.oid = cls.relnamespace
        WHERE ns.nspname = 'elitea_runtime'
          AND cls.relname = 'agent_graph_checkpoint_writers'
          AND con.conname = 'agent_graph_checkpoint_writers_run_root_thread'
    ) THEN
        ALTER TABLE elitea_runtime.agent_graph_checkpoint_writers
            ADD CONSTRAINT agent_graph_checkpoint_writers_run_root_thread CHECK (
                run_root_thread_id IS NULL
                OR octet_length(run_root_thread_id) BETWEEN 1 AND 1024
            ) NOT VALID;
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS agent_graph_checkpoint_writers_run_root_idx
    ON elitea_runtime.agent_graph_checkpoint_writers (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        checkpoint_family, definition_digest, run_root_thread_id
    )
    WHERE run_root_thread_id IS NOT NULL;
