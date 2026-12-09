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
-- A (entity_version_id, tool_id) pair with more than one row would collide
-- with `_entity_tool_unique`, so one row survives: the `agent` row if there is
-- one, else the lowest id. The tool selection is not lost with the others: the
-- survivor takes the `selected_tools` of the pair's most recently written row
-- (COALESCE(updated_at, created_at); a tie keeps the survivor's own), because
-- the relation route upserted a selection edit onto whichever row matched the
-- type it was sent, so the newest row holds the selection the user saved last.
--
-- Data only: idempotent (a second run finds no non-canonical row), no table and
-- no permission, so no shared sibling. A tenant schema without the table is
-- skipped.
DO $$
BEGIN
    IF to_regclass('entity_tool_mapping') IS NULL THEN
        RETURN;
    END IF;

    WITH pairs AS (
        SELECT DISTINCT entity_version_id, tool_id
          FROM entity_tool_mapping
         WHERE entity_type <> 'agent'
    ), candidates AS (
        SELECT mapping.id, mapping.entity_version_id, mapping.tool_id, mapping.selected_tools,
               row_number() OVER (PARTITION BY mapping.entity_version_id, mapping.tool_id
                                  ORDER BY (mapping.entity_type = 'agent') DESC, mapping.id) AS survivor_rank,
               row_number() OVER (PARTITION BY mapping.entity_version_id, mapping.tool_id
                                  ORDER BY COALESCE(mapping.updated_at, mapping.created_at) DESC NULLS LAST,
                                           (mapping.entity_type = 'agent') DESC, mapping.id) AS newest_rank
          FROM entity_tool_mapping AS mapping
          JOIN pairs USING (entity_version_id, tool_id)
    )
    UPDATE entity_tool_mapping AS survivor
       SET selected_tools = newest.selected_tools
      FROM candidates AS kept
      JOIN candidates AS newest
        ON newest.entity_version_id = kept.entity_version_id
       AND newest.tool_id = kept.tool_id
       AND newest.newest_rank = 1
     WHERE survivor.id = kept.id
       AND kept.survivor_rank = 1
       AND newest.id <> kept.id
       AND survivor.selected_tools IS DISTINCT FROM newest.selected_tools;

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
