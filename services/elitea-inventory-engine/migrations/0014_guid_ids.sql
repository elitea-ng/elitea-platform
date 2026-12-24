-- Projects and toolkits are named by a GUID (epic #4459, ADR-0068). The
-- project_id and application_id columns of every graph table hold a number; they
-- become uuid.
--
-- This migration never deletes a row. A graph costs model calls to extract, and
-- the answers of the models (extraction_checkpoints) are kept for a rebuild, so
-- every graph must come through the change with the same entities, relations,
-- sources and checkpoints.
--
-- The numbers become GUIDs in the upgrade (elitea-migrate upgrade), which has
-- the map from the number of a project and of a toolkit to its GUID. It converts
-- these tables, and the toolkit_id of a source (text) with them, before the
-- servers start, together with the rest of the database, and removes the rows of
-- a project or toolkit that no longer exists. When this migration runs after
-- that, every column is a uuid already and the migration has nothing to do.
--
-- It does one thing: a table that is empty and still holds the number type (a
-- new install, or a table that has no row yet) gets the uuid type. A table that
-- still holds the number type and has rows stops the migration with a message,
-- because no row can be mapped from a number to a GUID here; run the upgrade
-- first. The statement is safe to run again.
--
-- A check on project_id or application_id that tests "> 0" becomes "not the
-- all-zero GUID". A foreign key is dropped and put back with the same
-- definition, because a key cannot span a number on one side and a GUID on the
-- other. A primary key and an index follow the column.
DO $$
DECLARE
    tables CONSTANT text[] := ARRAY[
        'graphs', 'entities', 'relations', 'sources', 'documents',
        'deleted_toolkits', 'vector_staged_generations',
        'extraction_checkpoints', 'extraction_rebuilds'
    ];
    columns CONSTANT text[] := ARRAY['project_id', 'application_id'];
    kept record;
    item record;
    has_rows boolean;
BEGIN
    CREATE TEMPORARY TABLE guid_move_columns (
        table_name text NOT NULL,
        column_name text NOT NULL
    ) ON COMMIT DROP;
    CREATE TEMPORARY TABLE guid_move_constraints (
        table_name text NOT NULL,
        constraint_name text NOT NULL,
        kind "char" NOT NULL,
        definition text NOT NULL
    ) ON COMMIT DROP;

    -- The columns that are not a uuid yet.
    INSERT INTO guid_move_columns
    SELECT cls.relname, att.attname
    FROM pg_attribute att
    JOIN pg_class cls ON cls.oid = att.attrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    WHERE ns.nspname = 'inventory_graph'
      AND cls.relname = ANY (tables)
      AND cls.relkind = 'r'
      AND att.attname = ANY (columns)
      AND att.attnum > 0
      AND NOT att.attisdropped
      AND att.atttypid <> 'uuid'::regtype;

    -- A row with a number cannot be given a GUID here.
    FOR item IN SELECT DISTINCT table_name FROM guid_move_columns ORDER BY 1 LOOP
        EXECUTE format('SELECT EXISTS (SELECT 1 FROM inventory_graph.%I)', item.table_name)
           INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'the table inventory_graph.% holds rows whose project or toolkit is a number, and no GUID can be found for them here',
                            item.table_name
                USING HINT = 'Run the upgrade (elitea-migrate upgrade) first: it gives every graph the GUIDs of its project and toolkit and keeps its content. This migration deletes nothing.';
        END IF;
    END LOOP;

    INSERT INTO guid_move_constraints
    SELECT cls.relname, con.conname, con.contype,
           CASE con.contype
               WHEN 'c' THEN regexp_replace(
                   pg_get_constraintdef(con.oid),
                   '(\m(?:project|application)_id) > 0',
                   '\1 <> ''00000000-0000-0000-0000-000000000000''::uuid',
                   'g')
               ELSE pg_get_constraintdef(con.oid)
           END
    FROM pg_constraint con
    JOIN pg_class cls ON cls.oid = con.conrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    WHERE ns.nspname = 'inventory_graph'
      AND cls.relname IN (SELECT DISTINCT table_name FROM guid_move_columns)
      AND con.contype IN ('c', 'f')
      AND pg_get_constraintdef(con.oid) ~ '(project|application)_id';

    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE inventory_graph.%I DROP CONSTRAINT %I',
                       kept.table_name, kept.constraint_name);
    END LOOP;

    -- The tables are empty, so the new type has nothing to convert.
    FOR item IN SELECT * FROM guid_move_columns LOOP
        EXECUTE format(
            'ALTER TABLE inventory_graph.%I ALTER COLUMN %I TYPE uuid USING NULL::uuid',
            item.table_name, item.column_name);
    END LOOP;

    -- Every column has its new type now, so a key finds a match on both sides.
    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE inventory_graph.%I ADD CONSTRAINT %I %s',
                       kept.table_name, kept.constraint_name, kept.definition);
    END LOOP;
END
$$;
