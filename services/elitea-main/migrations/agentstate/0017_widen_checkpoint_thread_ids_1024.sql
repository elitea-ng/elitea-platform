-- Widen native ADK-Rust checkpoint and session writer thread_id ceilings from 512
-- to 1024 bytes so 6-tier nested checkpoint paths (up to 6x128B segments + root UUID)
-- persist cleanly across PostgreSQL checkpoints and claim-fenced journals.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.agent_graph_checkpoint_writers') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.agent_graph_checkpoint_writers
            DROP CONSTRAINT agent_graph_checkpoint_writers_identity,
            ADD CONSTRAINT agent_graph_checkpoint_writers_identity CHECK (
                octet_length(tenant_id) BETWEEN 1 AND 256
                AND resource_project_id > 0
                AND projection_project_id > 0
                AND octet_length(thread_id) BETWEEN 1 AND 1024
                AND octet_length(writer_claim_id) BETWEEN 1 AND 256
                AND octet_length(writer_execution_id) BETWEEN 1 AND 256
            );
    END IF;

    IF to_regclass('elitea_runtime.agent_graph_checkpoints') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.agent_graph_checkpoints
            DROP CONSTRAINT agent_graph_checkpoints_identity,
            ADD CONSTRAINT agent_graph_checkpoints_identity CHECK (
                octet_length(tenant_id) BETWEEN 1 AND 256
                AND octet_length(thread_id) BETWEEN 1 AND 1024
                AND octet_length(checkpoint_id) BETWEEN 1 AND 256
                AND octet_length(writer_claim_id) BETWEEN 1 AND 256
                AND octet_length(writer_execution_id) BETWEEN 1 AND 256
            );
    END IF;

    IF to_regclass('elitea_runtime.agent_session_writers') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.agent_session_writers
            DROP CONSTRAINT agent_session_writers_identity,
            ADD CONSTRAINT agent_session_writers_identity CHECK (
                octet_length(tenant_id) BETWEEN 1 AND 256
                AND resource_project_id > 0
                AND projection_project_id > 0
                AND octet_length(thread_id) BETWEEN 1 AND 1024
                AND octet_length(app_name) BETWEEN 1 AND 256
                AND octet_length(user_id) BETWEEN 1 AND 256
                AND octet_length(session_id) BETWEEN 1 AND 256
                AND octet_length(writer_claim_id) BETWEEN 1 AND 256
                AND octet_length(writer_execution_id) BETWEEN 1 AND 256
            );
    END IF;
END
$$;
