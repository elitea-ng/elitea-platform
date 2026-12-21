-- 0263_pipeline_trigger_external_condition_recheck.sql — a pipeline trigger
-- may now target `external_condition_recheck` (ADR-0045 Amendment 1, A1.7;
-- issue 4123).
--
-- Where Elitea is reachable from GitHub, a signed webhook can shorten the wait
-- between CI finishing and the next scheduled poll. That webhook is a pipeline
-- trigger of a new kind: it starts no run, and it only moves the next poll of
-- the matching waiting targets to now. The outbound poll stays the only source
-- of truth.
--
-- The kind joins the CHECK that 0159 widened to `workspace_thread`. The column
-- was varchar(16) and the new name is 26 characters, so it widens to 32 first.
-- The second constraint, pipeline_triggers_target_check, already admits it: a kind other
-- than `workspace_thread` carries no thread target, no prompt and no grant.
--
-- Idempotent and guarded on the table like 0159: a fixture tenant schema that
-- has not run 0133 has no table to alter. No permission.
DO $$
BEGIN
    IF to_regclass('pipeline_triggers') IS NOT NULL THEN
        ALTER TABLE pipeline_triggers ALTER COLUMN target_kind TYPE varchar(32);

        ALTER TABLE pipeline_triggers DROP CONSTRAINT IF EXISTS pipeline_triggers_target_kind_check;
        ALTER TABLE pipeline_triggers
            ADD CONSTRAINT pipeline_triggers_target_kind_check
            CHECK (target_kind IN ('pipeline', 'agent', 'workspace_thread', 'external_condition_recheck'));
    END IF;
END
$$;
