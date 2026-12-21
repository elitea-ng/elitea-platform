-- 0262_eval_runs_limit_unchecked.sql — which run limit a run could not check
-- (issue 4143).
--
-- A model call the price catalogue does not price adds tokens and no cost, so a
-- run's cost was read as $0 and a cost limit could never be reached and never
-- read "unknown". The orchestrator now knows when the cost it read is only a
-- lower bound, and a cost limit that the priced part has not reached cannot be
-- decided. `limit_unchecked` records that: 'cost' when a cost limit (per case or
-- per run) could not be checked for that reason. NULL when every limit could be
-- checked. It is a column of its own, beside `limit_reached`, because a run can
-- have reached its token limit and still be unable to check its cost limit.
--
-- Idempotent and guarded on the table like 0261: a fixture tenant schema that
-- has not run 0132 has no table to alter. No BEGIN/COMMIT.
DO $$
BEGIN
    IF to_regclass('eval_runs') IS NOT NULL THEN
        ALTER TABLE eval_runs ADD COLUMN IF NOT EXISTS limit_unchecked varchar(16) NULL;

        COMMENT ON COLUMN eval_runs.limit_unchecked IS
            'cost: a cost limit of the run could not be checked because a model call of the run has no catalogue price. NULL when every limit could be checked (issue 4143).';
    END IF;
END
$$;
