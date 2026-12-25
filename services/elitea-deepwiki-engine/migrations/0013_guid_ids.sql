-- Projects are named by a GUID (epic #4459, ADR-0068). Every project_id column
-- of the wiki tables and of the build space holds a number; it becomes uuid.
--
-- This migration never deletes a row. A wiki costs model calls to generate, so
-- it must come through the change with the same pages, graph, index and
-- sections.
--
-- The numbers become GUIDs in the upgrade (elitea-migrate upgrade), which has
-- the map from the number of a project to its GUID. It converts these tables
-- before the servers start, together with the rest of the database, and removes
-- the rows of a project that no longer exists. When this migration runs after
-- that, every project_id is a uuid already and the migration has nothing to do.
--
-- It does one thing: a table that is empty and still holds the number type (a
-- new install, or a table that has no row yet) gets the uuid type. A table that
-- still holds the number type and has rows stops the migration with a message,
-- because no row can be mapped from a number to a GUID here; run the upgrade
-- first. The statement is safe to run again.
--
-- A check on project_id that tests "> 0" becomes "not the all-zero GUID". A
-- foreign key is dropped and put back with the same definition, because a key
-- cannot span a number on one side and a GUID on the other. A primary key and
-- an index follow the column.
--
-- The tables are named. A database that the service shares with the platform has
-- other tables with a project_id in the same schema, and they are not this
-- service's to change.
DO $$
DECLARE
    wiki_tables CONSTANT text[] := ARRAY[
        'wikis', 'wiki_nodes', 'wiki_edges', 'wiki_bm25_meta', 'wiki_bm25_docs',
        'wiki_bm25_terms', 'wiki_bm25_postings', 'wiki_sections',
        'wiki_section_pages', 'wiki_stale_generations'
    ];
    moved record;
    kept record;
    has_rows boolean;
BEGIN
    CREATE TEMPORARY TABLE guid_move_tables (
        schema_name text NOT NULL,
        table_name text NOT NULL
    ) ON COMMIT DROP;
    CREATE TEMPORARY TABLE guid_move_constraints (
        schema_name text NOT NULL,
        table_name text NOT NULL,
        constraint_name text NOT NULL,
        definition text NOT NULL
    ) ON COMMIT DROP;

    -- The tables whose project_id is not a uuid yet.
    INSERT INTO guid_move_tables
    SELECT DISTINCT ns.nspname, cls.relname
    FROM pg_attribute att
    JOIN pg_class cls ON cls.oid = att.attrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    WHERE cls.relkind = 'r'
      AND ((ns.oid = to_regnamespace(current_schema())::oid AND cls.relname = ANY (wiki_tables))
        OR (ns.nspname = 'deepwiki_build' AND cls.relname = 'builds'))
      AND att.attname = 'project_id'
      AND att.attnum > 0
      AND NOT att.attisdropped
      AND att.atttypid <> 'uuid'::regtype;

    -- A row with a number cannot be given a GUID here.
    FOR moved IN SELECT * FROM guid_move_tables ORDER BY 1, 2 LOOP
        EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I.%I)', moved.schema_name, moved.table_name)
           INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'the table %.% holds rows whose project is a number, and no GUID can be found for them here',
                            moved.schema_name, moved.table_name
                USING HINT = 'Run the upgrade (elitea-migrate upgrade) first: it gives every wiki the GUID of its project and keeps its content. This migration deletes nothing.';
        END IF;
    END LOOP;

    INSERT INTO guid_move_constraints
    SELECT ns.nspname, cls.relname, con.conname,
           CASE con.contype
               WHEN 'c' THEN regexp_replace(
                   pg_get_constraintdef(con.oid),
                   '(\mproject_id) > 0',
                   '\1 <> ''00000000-0000-0000-0000-000000000000''::uuid',
                   'g')
               ELSE pg_get_constraintdef(con.oid)
           END
    FROM pg_constraint con
    JOIN pg_class cls ON cls.oid = con.conrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    JOIN guid_move_tables mt
      ON mt.schema_name = ns.nspname AND mt.table_name = cls.relname
    WHERE con.contype IN ('c', 'f')
      AND pg_get_constraintdef(con.oid) ~ 'project_id';

    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE %I.%I DROP CONSTRAINT %I',
                       kept.schema_name, kept.table_name, kept.constraint_name);
    END LOOP;

    -- The tables are empty, so the new type has nothing to convert.
    FOR moved IN SELECT * FROM guid_move_tables LOOP
        EXECUTE format(
            'ALTER TABLE %I.%I ALTER COLUMN project_id TYPE uuid USING NULL::uuid',
            moved.schema_name, moved.table_name);
    END LOOP;

    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s',
                       kept.schema_name, kept.table_name, kept.constraint_name,
                       kept.definition);
    END LOOP;
END
$$;
