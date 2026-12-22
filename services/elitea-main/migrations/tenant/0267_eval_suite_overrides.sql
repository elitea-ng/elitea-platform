-- 0267_eval_suite_overrides.sql — what one evaluation suite changes for itself
-- (issues 4140 and 4148).
--
-- A suite is the saved settings of starting a run (0244, 0246). It now also
-- states two things that hold for runs of THIS suite only:
--
--   dimension_overrides  a JSON object keyed by library dimension id, each value
--                        {weight?, target?, target_operator?}. The library row
--                        and every other suite keep their own weight and target.
--                        An absent field inherits the library value.
--   excluded_case_ids    a JSON array of dataset case ids left out of runs of this
--                        suite. The dataset's own `excluded` flag is separate:
--                        it keeps meaning "out of every run". Case ids are unique
--                        across datasets, so one list serves a suite used with
--                        any dataset; an id the run's dataset does not hold is
--                        ignored.
--
-- A run copies both into its snapshot when it starts (bindings, cases and
-- `snapshot.suite_overrides`) and never reads the suite again, so editing or
-- deleting a suite changes no run that started. An existing suite gets `{}` and
-- `[]`, which change nothing.
--
-- Idempotent and guarded on the table like 0262. No BEGIN/COMMIT.
DO $$
BEGIN
    IF to_regclass('eval_suites') IS NOT NULL THEN
        ALTER TABLE eval_suites ADD COLUMN IF NOT EXISTS dimension_overrides jsonb NOT NULL DEFAULT '{}'::jsonb;
        ALTER TABLE eval_suites ADD COLUMN IF NOT EXISTS excluded_case_ids jsonb NOT NULL DEFAULT '[]'::jsonb;

        ALTER TABLE eval_suites DROP CONSTRAINT IF EXISTS eval_suites_dimension_overrides_object_check;
        ALTER TABLE eval_suites ADD CONSTRAINT eval_suites_dimension_overrides_object_check
            CHECK (jsonb_typeof(dimension_overrides) = 'object');
        ALTER TABLE eval_suites DROP CONSTRAINT IF EXISTS eval_suites_excluded_case_ids_array_check;
        ALTER TABLE eval_suites ADD CONSTRAINT eval_suites_excluded_case_ids_array_check
            CHECK (jsonb_typeof(excluded_case_ids) = 'array');

        COMMENT ON COLUMN eval_suites.dimension_overrides IS
            'Weight and target of a library dimension for runs of this suite only, keyed by dimension id: {"<id>": {"weight": n, "target": n, "target_operator": ">="}}. Copied into the run snapshot at start (issue 4140).';
        COMMENT ON COLUMN eval_suites.excluded_case_ids IS
            'Dataset case ids left out of runs of this suite only. The dataset''s own excluded flag is separate. Copied into the run snapshot at start (issue 4148).';
    END IF;
END
$$;
