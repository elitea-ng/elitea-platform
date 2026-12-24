-- Projects are named by a GUID (epic #4459, ADR-0068). Every project_id
-- column of the wiki tables and of the build space holds a number; it becomes
-- uuid.
--
-- No row can be mapped from a number to a GUID here, and a wiki is rebuilt
-- from its repository, so the tables that hold a project_id are emptied and
-- every wiki is generated again. The vectors of the old wikis are not touched
-- here; they sit under namespaces that name a number and nothing reads them
-- any more.
--
-- A check on project_id that tests "> 0" becomes "not the all-zero GUID". A
-- foreign key is dropped and put back with the same definition, because a key
-- cannot span a number on one side and a GUID on the other. A primary key and
-- an index follow the column.
DO $$
DECLARE
    spaces CONSTANT oid[] := ARRAY[
        to_regnamespace(current_schema())::oid,
        to_regnamespace('deepwiki_build')::oid
    ];
    moved record;
    kept record;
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

    INSERT INTO guid_move_tables
    SELECT DISTINCT ns.nspname, cls.relname
    FROM pg_attribute att
    JOIN pg_class cls ON cls.oid = att.attrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    WHERE cls.relnamespace = ANY (spaces)
      AND cls.relkind = 'r'
      AND att.attname = 'project_id'
      AND att.attnum > 0
      AND NOT att.attisdropped;

    -- The rows first: one statement, so a foreign key between the tables is no
    -- obstacle.
    EXECUTE 'TRUNCATE TABLE ' || (
        SELECT string_agg(format('%I.%I', schema_name, table_name), ', ')
        FROM guid_move_tables
    );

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
