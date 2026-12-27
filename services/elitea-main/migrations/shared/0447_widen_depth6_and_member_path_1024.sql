-- 0447_widen_depth6_and_member_path_1024.sql — widen saved-child member paths
-- to 1024 bytes and ephemeral sub-agent nesting depth to 6.
--
-- Supports six-tier ordinary graph scopes and six-level sub-agent nesting
-- (shared contract application-composition-limits-v1.json and
-- agents.subagents_max_depth). Existing rows stay valid with no backfill.
--
-- Both changes only LOOSEN a CHECK, so every row already satisfies the new
-- one. The new constraints are added NOT VALID (no scan while the exclusive
-- lock is held) and validated afterwards (SHARE UPDATE EXCLUSIVE, which does
-- not block reads or writes). The primary key of the member_path table is
-- (execution_id, generation, scope_id, member_path): with member_path at 1024
-- bytes the entry stays far below the btree row limit of about 2700 bytes,
-- like the existing UNIQUE over graph_thread_id (also 1024).
--
-- Idempotent. No permission. No BEGIN/COMMIT: the ledgered runner wraps the
-- file. lock_timeout bounds the wait for the table lock.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    constraint_name text;
BEGIN
    FOR constraint_name IN
        SELECT c.conname
        FROM pg_constraint AS c
        WHERE c.conrelid = 'elitea_runtime.execution_saved_child_definitions'::regclass
          AND c.contype = 'c'
          AND pg_get_constraintdef(c.oid) ~* 'octet_length\s*\(\s*member_path\s*\)'
    LOOP
        EXECUTE format(
            'ALTER TABLE elitea_runtime.execution_saved_child_definitions DROP CONSTRAINT IF EXISTS %I',
            constraint_name
        );
    END LOOP;

    ALTER TABLE elitea_runtime.execution_saved_child_definitions
        ADD CONSTRAINT execution_saved_child_definitions_member_path_check
        CHECK (octet_length(member_path) <= 1024) NOT VALID;
    ALTER TABLE elitea_runtime.execution_saved_child_definitions
        VALIDATE CONSTRAINT execution_saved_child_definitions_member_path_check;
END
$$;

DO $$
BEGIN
    ALTER TABLE elitea_runtime.ephemeral_agents
        DROP CONSTRAINT IF EXISTS ephemeral_agents_depth;
    ALTER TABLE elitea_runtime.ephemeral_agents
        ADD CONSTRAINT ephemeral_agents_depth CHECK (
            -- IS NOT NULL first: a NULL parent must make the depth 2..6 arm
            -- false, not unknown (a CHECK passes on unknown).
            (depth = 1 AND parent_agent_id IS NULL)
            OR (depth BETWEEN 2 AND 6 AND parent_agent_id IS NOT NULL
                AND parent_agent_id ~ '^a_[0-9a-f]{8}$' AND parent_agent_id <> agent_id)
        ) NOT VALID;
    ALTER TABLE elitea_runtime.ephemeral_agents
        VALIDATE CONSTRAINT ephemeral_agents_depth;
END
$$;

COMMENT ON COLUMN elitea_runtime.ephemeral_agents.depth IS
    '1 for a sub-agent of the run''s agent, 2 through 6 for nested sub-agents started by another sub-agent (ADR-0050 decision 4).';
COMMENT ON COLUMN elitea_runtime.ephemeral_agents.parent_agent_id IS
    'The sub-agent of the same run that started this one (depth 2 through 6); NULL for a sub-agent of the run''s agent (depth 1).';
