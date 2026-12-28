-- 0284_keep_ready.sql — "Keep ready" on the link between an agent version and
-- a toolkit (ADR-0073, issue 4812).
--
-- entity_tool_mapping.keep_ready
--   true: the definitions of this toolkit's tools are always sent to the model
--   with the agent's requests. Off by default; every existing link stays off.
--   It is part of the agent version beside selected_tools, so a publish, a
--   fork, an export and an import carry it.
--
-- Additive and idempotent. No BEGIN/COMMIT. A fixture tenant without the
-- table has nothing to alter.

SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
    IF to_regclass(quote_ident(current_schema()) || '.entity_tool_mapping') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE entity_tool_mapping ADD COLUMN IF NOT EXISTS keep_ready boolean NOT NULL DEFAULT false;

    COMMENT ON COLUMN entity_tool_mapping.keep_ready IS
        'ADR-0073: the author keeps the tool definitions of this toolkit ready in every model request of the agent. Off by default.';
END
$$;
