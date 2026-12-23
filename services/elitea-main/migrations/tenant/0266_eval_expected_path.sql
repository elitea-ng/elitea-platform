-- 0266_eval_expected_path.sql — the expected tool path of an evaluation case
-- and the built-in dimension that scores it (issue 4135).
--
-- eval_dataset_cases.expected_path holds the rules of one case as one JSON
-- object, or NULL for a case with none (every case before this): required tool
-- calls (a tool, optionally with arguments it must carry) and how they are
-- matched, forbidden tools, and the most repeated calls and tool calls the case
-- may make. The platform judges them with code, on
-- every step of the case's agent run; no model is asked. A run copies the
-- rules into its snapshot when it starts, so editing a case changes no run.
--
-- The built-in dimension "Expected path" is one platform-tier row per tenant
-- schema with the engine `path`: binary, higher is better, target 1. It is
-- created the first time a case of the project gets rules (not here, so a
-- project that never states a rule has no new library row). A run
-- that selects it gets one result per case: 1 when no rule is broken, 0 with
-- the broken rules named, and `skipped` (with the reason) for a case that has
-- no rules or a run that does not execute the agent. The library renders a
-- platform row read-only and the routes refuse to change or delete it.
-- eval_dimensions_engines_known_check admits `path` for it; the dimension
-- routes still refuse an authored `path` row.
--
-- Idempotent and guarded on the tables like 0262: a fixture tenant schema that
-- has not run 0130/0132 has nothing to alter. No BEGIN/COMMIT.
DO $$
BEGIN
    IF to_regclass('eval_dataset_cases') IS NOT NULL THEN
        ALTER TABLE eval_dataset_cases ADD COLUMN IF NOT EXISTS expected_path jsonb NULL;

        ALTER TABLE eval_dataset_cases DROP CONSTRAINT IF EXISTS eval_dataset_cases_expected_path_object_check;
        ALTER TABLE eval_dataset_cases ADD CONSTRAINT eval_dataset_cases_expected_path_object_check
            CHECK (expected_path IS NULL OR jsonb_typeof(expected_path) = 'object');

        COMMENT ON COLUMN eval_dataset_cases.expected_path IS
            'The case''s expected tool path as one JSON object: required_calls [{tool, arguments?}], forbidden_tools [name], max_tool_calls n, match, allowed_repeats n. NULL means no rules (issue 4135).';
    END IF;

    IF to_regclass('eval_dimensions') IS NOT NULL THEN
        ALTER TABLE eval_dimensions DROP CONSTRAINT IF EXISTS eval_dimensions_engines_known_check;
        ALTER TABLE eval_dimensions ADD CONSTRAINT eval_dimensions_engines_known_check
            CHECK (allowed_engines <@ ARRAY['ai', 'human', 'code', 'path']::text[]);

        -- One built-in "Expected path" row at most. The repository creates it
        -- (ON CONFLICT DO NOTHING) the first time a case of the project gets
        -- rules, so a project that never states a rule gains no library row.
        CREATE UNIQUE INDEX IF NOT EXISTS eval_dimensions_platform_path_idx
            ON eval_dimensions ((1))
            WHERE tier = 'platform' AND allowed_engines = ARRAY['path']::text[];
    END IF;
END
$$;
