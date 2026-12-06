-- 0318: the baseline guardrail rows of a new install (ADR-0058 decision 3,
-- "A baseline guardrail row"; story E1.12, issue 2353).
--
-- A new install has no guardrail row, so nothing inspects content. This
-- migration gives a FRESH install three rows that are on, all with the
-- action flag (they record, they never block or change content):
--
--   baseline-secrets-input     the built-in secrets detector on input
--   baseline-secrets-output    the built-in secrets detector on output
--   baseline-prompt-injection  the built-in heuristic detector in the
--                              prompt_injection slot, on input
--
-- The condition is the load-bearing line. The rows are inserted only when
-- elitea_runtime.is_fresh_install() holds (every account is the untouched
-- bootstrap seed, or there is none; shared 0305) AND gateway.governance_config
-- holds no guardrail row; without the function (a database built without
-- 0305) nothing is inserted. An upgrade has real users or its own rows, and a
-- backup restored into a new database has users: neither gets anything
-- switched on. The ledgered runner applies this file once, so an
-- administrator who deletes the rows later does not get them back on a
-- restart.
--
-- The row bodies are valid cases of the shared guardrail case file
-- (services/elitea-llm-gateway/internal/guardrail/testdata/rows.json): the
-- gateway's ParseRow and elitea-main's write-side check both accept them,
-- and a test parses this file's JSON with each.
DO $$
BEGIN
    IF to_regclass('gateway.governance_config') IS NULL THEN
        RETURN;
    END IF;
    -- The install fact is shared 0305's single definition. A database
    -- built without 0305 (a test template of an older corpus) has no fact,
    -- so it gets no rows: never guess a fresh install.
    IF to_regprocedure('elitea_runtime.is_fresh_install()') IS NULL THEN
        RETURN;
    END IF;
    IF NOT elitea_runtime.is_fresh_install() THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM gateway.governance_config WHERE type = 'guardrail') THEN
        RETURN;
    END IF;
    INSERT INTO gateway.governance_config (type, section, name, data, enabled)
    VALUES
        ('guardrail', 'governance', 'baseline-secrets-input',
         '{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "flag"}]}}'::jsonb, true),
        ('guardrail', 'governance', 'baseline-secrets-output',
         '{"guardrail": {"stage": "output", "detectors": [{"type": "secrets", "action": "flag"}]}}'::jsonb, true),
        ('guardrail', 'governance', 'baseline-prompt-injection',
         '{"guardrail": {"stage": "input", "detectors": [{"type": "injection_heuristic", "action": "flag", "content": "all", "slot": "prompt_injection"}]}}'::jsonb, true)
    ON CONFLICT DO NOTHING;
END
$$;
