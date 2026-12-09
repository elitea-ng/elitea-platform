-- Store every toolkit attachment under the one entity_type a run reads
-- (issue 3349).
--
-- WHAT IS THERE. `entity_tool_mapping.entity_type` is `agent` for agents and
-- pipelines alike: it is the legacy runtime's only tool entity type, and the
-- run-time projections of a version's tools (the turn and version reads in
-- internal/db/queries/agent_chat.sql) select only `agent` rows. Two writers
-- stored other values:
--
--   * the toolkit relation route stored whatever `entity_type` its caller
--     sent, so an API client that sent `pipeline` made an attachment the
--     editor listed and no pipeline run saw (the toolkit node then refused to
--     start with "not attached to this pipeline");
--   * the import and the fork stored `application`, so an imported or forked
--     agent listed its toolkits and ran without them.
--
-- Both writers now store `agent` (toolrelation.EntityType).
--
-- WHAT THIS DOES. Rewrites every row whose type is not `agent` to `agent`.
-- A row whose (entity_version_id, tool_id) pair already has an `agent` row
-- would collide with `_entity_tool_unique`; it is deleted instead, because the
-- `agent` row is the one every run has been reading. Two non-canonical rows of
-- one pair (one `pipeline`, one `application`) keep the lower id.
--
-- Data only: idempotent (a second run finds no non-canonical row), no table and
-- no permission, so no shared sibling. A tenant schema without the table is
-- skipped.
DO $$
BEGIN
    IF to_regclass('entity_tool_mapping') IS NULL THEN
        RETURN;
    END IF;

    DELETE FROM entity_tool_mapping AS stale
     WHERE stale.entity_type <> 'agent'
       AND EXISTS (
           SELECT 1 FROM entity_tool_mapping AS kept
            WHERE kept.entity_version_id = stale.entity_version_id
              AND kept.tool_id = stale.tool_id
              AND (kept.entity_type = 'agent' OR kept.id < stale.id)
       );

    UPDATE entity_tool_mapping
       SET entity_type = 'agent'
     WHERE entity_type <> 'agent';
END
$$;
