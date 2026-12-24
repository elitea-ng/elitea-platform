-- Projects and toolkits are named by a GUID (epic #4459, ADR-0068). The
-- project_id and application_id columns of every graph table hold a number;
-- they become uuid.
--
-- A graph is rebuilt from its sources, and no row can be mapped from a number
-- to a GUID here, so the rows go with the old ids: the tables are emptied in
-- one statement and every source runs again. The vectors of the old graphs are
-- not touched here; they sit under namespaces that name a number and nothing
-- reads them any more.
--
-- The statement is safe on an empty table and on a full one.
--
-- A check on project_id or application_id that tests "> 0" becomes "not the
-- all-zero GUID". A foreign key is dropped and put back with the same
-- definition, because a key cannot span a number on one side and a GUID on
-- the other. A primary key and an index follow the column.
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
BEGIN
    CREATE TEMPORARY TABLE guid_move_constraints (
        table_name text NOT NULL,
        constraint_name text NOT NULL,
        kind "char" NOT NULL,
        definition text NOT NULL
    ) ON COMMIT DROP;

    -- The rows first: one statement, so a foreign key between the tables is no
    -- obstacle.
    EXECUTE 'TRUNCATE TABLE ' || (
        SELECT string_agg(format('inventory_graph.%I', name), ', ')
        FROM unnest(tables) AS name
    );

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
      AND cls.relname = ANY (tables)
      AND con.contype IN ('c', 'f')
      AND pg_get_constraintdef(con.oid) ~ '(project|application)_id';

    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE inventory_graph.%I DROP CONSTRAINT %I',
                       kept.table_name, kept.constraint_name);
    END LOOP;

    FOR item IN
        SELECT cls.relname AS table_name, att.attname AS column_name
        FROM pg_attribute att
        JOIN pg_class cls ON cls.oid = att.attrelid
        JOIN pg_namespace ns ON ns.oid = cls.relnamespace
        WHERE ns.nspname = 'inventory_graph'
          AND cls.relname = ANY (tables)
          AND att.attname = ANY (columns)
          AND att.attnum > 0
          AND NOT att.attisdropped
    LOOP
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
