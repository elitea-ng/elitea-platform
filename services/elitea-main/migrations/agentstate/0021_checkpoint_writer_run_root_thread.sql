-- Stamp the owning run root thread on checkpoint writer rows so the durable
-- MAX_CHILD_THREADS (129) count stays exact across concurrent activations,
-- takeovers, and cross-execution continuations without scanning unrelated runs
-- that share a pipeline definition_digest.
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
            );
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS agent_graph_checkpoint_writers_run_root_idx
    ON elitea_runtime.agent_graph_checkpoint_writers (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        checkpoint_family, definition_digest, run_root_thread_id
    )
    WHERE run_root_thread_id IS NOT NULL;
