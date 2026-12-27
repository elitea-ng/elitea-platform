-- 0279_eval_path_dimensions_by_rule.sql — the expected tool path is scored by
-- three built-in dimensions, one per group of rules (issue 4135).
--
-- 0267 added one platform dimension, "Expected path", that scores all the rules
-- of a case in one number. A case that kept its budget but called a forbidden
-- tool and a case that broke the budget alone got the same 0, and a case with
-- no rule of one kind could not say that this kind did not apply.
--
-- eval_dimensions.path_rule names the group of rules a path dimension scores:
-- tool_match (the required calls, their arguments and their order),
-- forbidden_tools, or step_budget (the most tool calls and the allowed
-- repeats). NULL is the dimension that scores every rule, which is the row
-- 0267 made: it stays, so a run that selects it and every result it already
-- holds are unchanged.
--
-- The one-row unique index of 0267 allowed a single path dimension per tenant
-- schema. It becomes one row per rule. The repository creates the three rows
-- (ON CONFLICT DO NOTHING) the first time a case of the project gets rules, as
-- it did for the first one, so a project that never states a rule gains no
-- library row. A run copies the rule into its snapshot, so a later change of
-- the row changes no run.
--
-- Idempotent and guarded on the table like 0267. No BEGIN/COMMIT. A statement
-- that cannot get its lock in 5 seconds fails the migration, so a long
-- transaction on the table is a refusal to start and never a stalled schema.
SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
    IF to_regclass('eval_dimensions') IS NOT NULL THEN
        ALTER TABLE eval_dimensions ADD COLUMN IF NOT EXISTS path_rule text NULL;

        ALTER TABLE eval_dimensions DROP CONSTRAINT IF EXISTS eval_dimensions_path_rule_check;
        ALTER TABLE eval_dimensions ADD CONSTRAINT eval_dimensions_path_rule_check
            CHECK (path_rule IS NULL
                   OR (path_rule IN ('tool_match', 'forbidden_tools', 'step_budget')
                       AND allowed_engines = ARRAY['path']::text[]));

        COMMENT ON COLUMN eval_dimensions.path_rule IS
            'The group of expected-path rules a path dimension scores: tool_match, forbidden_tools or step_budget. NULL scores all of them. Set only on the built-in platform rows (issue 4135).';

        DROP INDEX IF EXISTS eval_dimensions_platform_path_idx;
        CREATE UNIQUE INDEX IF NOT EXISTS eval_dimensions_platform_path_rule_idx
            ON eval_dimensions ((COALESCE(path_rule, '')))
            WHERE tier = 'platform' AND allowed_engines = ARRAY['path']::text[];
    END IF;
END
$$;
