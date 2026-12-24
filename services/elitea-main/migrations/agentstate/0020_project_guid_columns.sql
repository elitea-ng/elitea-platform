-- Projects are named by a GUID (epic #4459, ADR-0068). The project columns of the
-- agent-state history hold a number; they become uuid.
--
-- The tenant_id columns are text and keep their type: from now on they hold the
-- canonical GUID text of the project (lower case, with dashes).
--
-- Agent sessions, checkpoints and sandbox rows name a project by number, and
-- nothing can map such a row to a GUID here, so the rows go with the old ids.
-- The statement is safe on an empty table and on a full one. A session that is
-- cut off starts again from its chat history.
--
-- A check that tests `project_id > 0` is rewritten to "not the all-zero GUID".
-- A foreign key is dropped and put back with the same definition, because a
-- key cannot span a number on one side and a GUID on the other.
DO $$
DECLARE
    tables CONSTANT text[] := ARRAY[
        'agent_graph_checkpoint_writers', 'agent_graph_checkpoints',
        'agent_session_writers', 'agent_session_app_states',
        'agent_session_user_states', 'agent_sessions', 'agent_session_events',
        'sandbox_jobs', 'sandbox_dispatches', 'sandbox_run_failure_details',
        'rust_compiled_snapshots', 'sandbox_skill_outputs'
    ];
    columns CONSTANT text[] := ARRAY[
        'resource_project_id', 'projection_project_id', 'project_id'
    ];
    kept record;
    item record;
BEGIN
    CREATE TEMPORARY TABLE guid_move_constraints (
        table_name text NOT NULL,
        constraint_name text NOT NULL,
        kind "char" NOT NULL,
        definition text NOT NULL
    ) ON COMMIT DROP;

    -- The rows first: the tables are emptied in one statement, so a foreign key
    -- between them is no obstacle.
    EXECUTE 'TRUNCATE TABLE ' || (
        SELECT string_agg(format('elitea_runtime.%I', name), ', ')
        FROM unnest(tables) AS name
    );

    INSERT INTO guid_move_constraints
    SELECT cls.relname, con.conname, con.contype,
           CASE con.contype
               WHEN 'c' THEN regexp_replace(
                   pg_get_constraintdef(con.oid),
                   '(\m[a-z_]*project_id) > 0',
                   '\1 <> ''00000000-0000-0000-0000-000000000000''::uuid',
                   'g')
               ELSE pg_get_constraintdef(con.oid)
           END
    FROM pg_constraint con
    JOIN pg_class cls ON cls.oid = con.conrelid
    JOIN pg_namespace ns ON ns.oid = cls.relnamespace
    WHERE ns.nspname = 'elitea_runtime'
      AND cls.relname = ANY (tables)
      AND con.contype IN ('c', 'f')
      AND pg_get_constraintdef(con.oid) ~ 'project_id';

    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE elitea_runtime.%I DROP CONSTRAINT %I',
                       kept.table_name, kept.constraint_name);
    END LOOP;

    FOR item IN
        SELECT cls.relname AS table_name, att.attname AS column_name
        FROM pg_attribute att
        JOIN pg_class cls ON cls.oid = att.attrelid
        JOIN pg_namespace ns ON ns.oid = cls.relnamespace
        WHERE ns.nspname = 'elitea_runtime'
          AND cls.relname = ANY (tables)
          AND att.attname = ANY (columns)
          AND att.attnum > 0
          AND NOT att.attisdropped
    LOOP
        EXECUTE format(
            'ALTER TABLE elitea_runtime.%I ALTER COLUMN %I TYPE uuid USING NULL::uuid',
            item.table_name, item.column_name);
    END LOOP;

    -- Every column has its new type now, so a key finds a match on both sides.
    FOR kept IN SELECT * FROM guid_move_constraints LOOP
        EXECUTE format('ALTER TABLE elitea_runtime.%I ADD CONSTRAINT %I %s',
                       kept.table_name, kept.constraint_name, kept.definition);
    END LOOP;
END
$$;
