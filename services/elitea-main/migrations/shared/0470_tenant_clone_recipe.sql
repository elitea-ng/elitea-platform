-- 0470_tenant_clone_recipe.sql — a new project is made from a written-down
-- recipe, not by reading the whole catalog (issue 5011).
--
-- Why. create_tenant_schema (the converted form, ADR-0068) copies the template
-- schema elitea_tenant_baseline by elitea_runtime.clone_tenant_structure. That
-- function found the objects of the template with about twenty queries of the
-- form "every row of pg_class / pg_constraint / pg_type / ... whose namespace is
-- the template". The system catalogs have no index on the namespace, so each
-- query read every row of the catalog, and the catalog holds about 450 rows per
-- project: the time of one creation grew with the number of projects (about 0.3 s
-- with a few projects, 3 s with two thousand, measured).
--
-- What. The template never changes after the switch, so what the function reads
-- from it can be read once:
--
--   elitea_runtime.tenant_clone_statements(src, dst)   the statements that copy
--       a schema, as rows (the old body of clone_tenant_structure, with the
--       same refusals, but returning the statements instead of running them).
--   elitea_runtime.record_tenant_baseline_recipe()     writes those statements
--       for the template into the body of elitea_runtime.tenant_baseline_recipe(),
--       a function that only the owner role can replace. (A table would be
--       readable and, through the default privileges of the app role, writable by
--       it, and the owner runs what the recipe says.)
--   elitea_runtime.clone_tenant_structure(src, dst)    runs the recorded recipe
--       when src is the template and a recipe is recorded; otherwise it makes
--       the statements and runs them, exactly as before.
--
-- The result is the same schema: the recipe is the list of statements that the
-- old function ran, in the same order (a test compares the catalog, the ledger and
-- the privileges of a project made by each way). The template is recorded here when it
-- exists (an installation that is converted already) and by the conversion step
-- right after it copies the template (an installation that converts later).
--
-- create_tenant_schema also asked "does this schema hold a table" by reading
-- every row of pg_class, even when the schema does not exist. It now asks the
-- catalog about the schema first. Only an installation that is converted has the
-- function in that form; the others get it from the conversion step.
--
-- No BEGIN/COMMIT: the ledgered runner wraps the file. It creates and replaces
-- functions only (a function takes its lock for the instant of the replace, and
-- gives up after 5 seconds), and reads the catalog once for the recipe.

SELECT set_config('lock_timeout', '5s', true);

-- The statements that copy one tenant schema, in the order they run. A row of a
-- trigger carries the table and the trigger name: it is skipped when an event
-- trigger of the database has put that trigger on the new table already.
CREATE OR REPLACE FUNCTION elitea_runtime.tenant_clone_statements(src text, dst text)
RETURNS TABLE (o_ord integer, o_stmt text, o_guard_table text, o_guard_trigger text)
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $stmts$
DECLARE
    src_oid oid := to_regnamespace(quote_ident(src));
    r record;
    n integer := 0;
BEGIN
    IF src_oid IS NULL THEN
        RAISE EXCEPTION 'clone_tenant_structure: the schema % does not exist', src USING ERRCODE = '3F000';
    END IF;
    IF dst IS NULL OR dst = src THEN
        RAISE EXCEPTION 'clone_tenant_structure: % is not a target schema', dst USING ERRCODE = '22023';
    END IF;
    -- What the copy cannot carry is refused, so a later migration that adds such
    -- an object stops here and does not leave it out of new projects.
    FOR r IN
        SELECT 'an object of the kind ' || c.relkind::text || ': ' || c.relname AS what
          FROM pg_class c
         WHERE c.relnamespace = src_oid AND c.relkind NOT IN ('r', 'S', 'i')
        UNION ALL
        SELECT 'a table with options, row security, a replica identity, a parent or partitions: ' || c.relname
          FROM pg_class c
         WHERE c.relnamespace = src_oid AND c.relkind = 'r'
           AND (c.reloptions IS NOT NULL OR c.relrowsecurity OR c.relreplident <> 'd' OR c.relispartition
                OR EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid OR i.inhparent = c.oid))
        UNION ALL
        SELECT 'a policy on ' || c.relname FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid WHERE c.relnamespace = src_oid
        UNION ALL
        SELECT 'a rule on ' || c.relname FROM pg_rewrite w JOIN pg_class c ON c.oid = w.ev_class WHERE c.relnamespace = src_oid
        UNION ALL
        SELECT 'extended statistics ' || e.stxname FROM pg_statistic_ext e WHERE e.stxnamespace = src_oid
        UNION ALL
        SELECT 'the type ' || t.typname FROM pg_type t
         WHERE t.typnamespace = src_oid AND t.typtype <> 'c' AND NOT (t.typtype = 'b' AND t.typcategory = 'A')
        UNION ALL
        SELECT 'a function that is not a plain function or procedure: ' || p.proname FROM pg_proc p
         WHERE p.pronamespace = src_oid AND p.prokind NOT IN ('f', 'p')
        UNION ALL
        SELECT 'a privilege on the function ' || p.proname FROM pg_proc p WHERE p.pronamespace = src_oid AND p.proacl IS NOT NULL
        UNION ALL
        SELECT 'an index that is not valid: ' || c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
         WHERE c.relnamespace = src_oid AND NOT i.indisvalid
        UNION ALL
        SELECT 'a constraint of the kind ' || k.contype::text || ': ' || k.conname FROM pg_constraint k
         WHERE k.connamespace = src_oid AND k.contype NOT IN ('p', 'u', 'x', 'c', 'f', 'n')
        ORDER BY 1
    LOOP
        RAISE EXCEPTION 'clone_tenant_structure: % has %, which this function does not copy', src, r.what USING ERRCODE = '0A000';
    END LOOP;

    n := n + 1; o_ord := n; o_guard_table := NULL; o_guard_trigger := NULL;
    o_stmt := format('CREATE SCHEMA IF NOT EXISTS %I', dst);
    RETURN NEXT;

    -- Tables, with columns, comments, checks, NOT NULL constraints, defaults,
    -- identity, storage and generated columns, copied as they are (not as text).
    FOR r IN SELECT c.relname, c.relpersistence FROM pg_class c
              WHERE c.relnamespace = src_oid AND c.relkind = 'r' ORDER BY c.relname LOOP
        n := n + 1; o_ord := n;
        o_stmt := format('CREATE %s TABLE %I.%I (LIKE %I.%I INCLUDING COMMENTS INCLUDING CONSTRAINTS INCLUDING DEFAULTS INCLUDING GENERATED INCLUDING IDENTITY INCLUDING STORAGE INCLUDING COMPRESSION)',
                         CASE r.relpersistence WHEN 'u' THEN 'UNLOGGED' ELSE '' END, dst, r.relname, src, r.relname);
        RETURN NEXT;
    END LOOP;

    -- The sequences of the columns that keep a number (the sequence of an identity
    -- column was made with its table).
    FOR r IN
        SELECT c.relname, s.seqtypid::regtype AS typ, s.seqstart, s.seqincrement, s.seqmin, s.seqmax, s.seqcache, s.seqcycle,
               o.tbl, o.col
          FROM pg_class c
          JOIN pg_sequence s ON s.seqrelid = c.oid
          LEFT JOIN LATERAL (SELECT t.relname AS tbl, a.attname AS col, d.deptype
                               FROM pg_depend d
                               JOIN pg_class t ON t.oid = d.refobjid
                               JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
                              WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
                                AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')) o ON true
         WHERE c.relnamespace = src_oid AND c.relkind = 'S' AND o.deptype IS DISTINCT FROM 'i'
         ORDER BY c.relname
    LOOP
        n := n + 1; o_ord := n;
        o_stmt := format('CREATE SEQUENCE %I.%I AS %s INCREMENT BY %s MINVALUE %s MAXVALUE %s START WITH %s CACHE %s %s%s',
                         dst, r.relname, r.typ, r.seqincrement, r.seqmin, r.seqmax, r.seqstart, r.seqcache,
                         CASE WHEN r.seqcycle THEN 'CYCLE' ELSE 'NO CYCLE' END,
                         CASE WHEN r.tbl IS NULL THEN '' ELSE format(' OWNED BY %I.%I.%I', dst, r.tbl, r.col) END);
        RETURN NEXT;
    END LOOP;

    -- LIKE copied every default as it is (gen_random_uuid() and constants stay
    -- exact); the ones that call nextval of a sequence still point at the source.
    FOR r IN SELECT c.relname AS tbl, a.attname AS col, pg_get_expr(d.adbin, d.adrelid) AS expr
               FROM pg_attrdef d
               JOIN pg_class c ON c.oid = d.adrelid
               JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
              WHERE c.relnamespace = src_oid AND a.attgenerated = ''
                AND EXISTS (SELECT 1 FROM pg_depend dep JOIN pg_class sq ON sq.oid = dep.refobjid AND sq.relkind = 'S'
                             WHERE dep.classid = 'pg_attrdef'::regclass AND dep.objid = d.oid AND dep.refclassid = 'pg_class'::regclass)
              ORDER BY c.relname, a.attnum LOOP
        n := n + 1; o_ord := n;
        o_stmt := format('ALTER TABLE %I.%I ALTER COLUMN %I SET DEFAULT %s', dst, r.tbl, r.col, replace(r.expr, src, dst));
        RETURN NEXT;
    END LOOP;

    -- Keys first, then the foreign keys that point at them (the checks and the
    -- NOT NULL constraints came with LIKE, as the same expression). The names stay.
    FOR r IN SELECT c.relname AS tbl, k.conname, pg_get_constraintdef(k.oid) AS def
               FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
              WHERE c.relnamespace = src_oid AND k.contype IN ('p', 'u', 'x', 'f')
              ORDER BY CASE k.contype WHEN 'f' THEN 1 ELSE 0 END, c.relname, k.conname LOOP
        n := n + 1; o_ord := n;
        o_stmt := format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s', dst, r.tbl, r.conname, replace(r.def, src, dst));
        RETURN NEXT;
    END LOOP;

    -- LIKE copies a check as a valid one. One that the source holds as NOT VALID
    -- (it guards new rows only) is made again from its definition.
    FOR r IN SELECT c.relname AS tbl, k.conname, pg_get_constraintdef(k.oid) AS def
               FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
              WHERE c.relnamespace = src_oid AND k.contype = 'c' AND NOT k.convalidated ORDER BY c.relname, k.conname LOOP
        n := n + 1; o_ord := n;
        o_stmt := format('ALTER TABLE %I.%I DROP CONSTRAINT %I', dst, r.tbl, r.conname);
        RETURN NEXT;
        n := n + 1; o_ord := n;
        o_stmt := format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s', dst, r.tbl, r.conname, replace(r.def, src, dst));
        RETURN NEXT;
    END LOOP;

    FOR r IN SELECT pg_get_indexdef(i.indexrelid) AS def
               FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid
              WHERE c.relnamespace = src_oid
                AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid AND k.contype IN ('p', 'u', 'x'))
              ORDER BY 1 LOOP
        n := n + 1; o_ord := n;
        o_stmt := replace(r.def, src, dst);
        RETURN NEXT;
    END LOOP;

    FOR r IN SELECT p.oid FROM pg_proc p
              WHERE p.pronamespace = src_oid
                AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
              ORDER BY p.proname, pg_get_function_identity_arguments(p.oid) LOOP
        n := n + 1; o_ord := n;
        o_stmt := replace(pg_get_functiondef(r.oid), src, dst);
        RETURN NEXT;
    END LOOP;

    FOR r IN SELECT t.oid, t.tgname, t.tgenabled, c.relname AS tbl
               FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
              WHERE c.relnamespace = src_oid AND NOT t.tgisinternal ORDER BY c.relname, t.tgname LOOP
        n := n + 1; o_ord := n;
        o_stmt := replace(pg_get_triggerdef(r.oid), src, dst);
        o_guard_table := r.tbl; o_guard_trigger := r.tgname;
        RETURN NEXT;
        o_guard_table := NULL; o_guard_trigger := NULL;
        IF r.tgenabled <> 'O' THEN
            n := n + 1; o_ord := n;
            o_stmt := format('ALTER TABLE %I.%I %s TRIGGER %I', dst, r.tbl,
                             CASE r.tgenabled WHEN 'D' THEN 'DISABLE' WHEN 'R' THEN 'ENABLE REPLICA' WHEN 'A' THEN 'ENABLE ALWAYS' ELSE 'ENABLE' END, r.tgname);
            RETURN NEXT;
        END IF;
    END LOOP;

    -- Comments on the objects that LIKE does not carry (the comments on columns came with it).
    FOR r IN SELECT format('COMMENT ON %s %I.%I IS %L',
                           CASE c.relkind WHEN 'r' THEN 'TABLE' WHEN 'S' THEN 'SEQUENCE' ELSE 'INDEX' END, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_class c ON c.oid = d.objoid
              WHERE d.classoid = 'pg_class'::regclass AND d.objsubid = 0 AND c.relnamespace = src_oid
              ORDER BY c.relname LOOP
        n := n + 1; o_ord := n; o_stmt := r.stmt;
        RETURN NEXT;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON CONSTRAINT %I ON %I.%I IS %L', k.conname, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_constraint k ON k.oid = d.objoid JOIN pg_class c ON c.oid = k.conrelid
              WHERE d.classoid = 'pg_constraint'::regclass AND c.relnamespace = src_oid ORDER BY c.relname, k.conname LOOP
        n := n + 1; o_ord := n; o_stmt := r.stmt;
        RETURN NEXT;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON TRIGGER %I ON %I.%I IS %L', t.tgname, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_trigger t ON t.oid = d.objoid JOIN pg_class c ON c.oid = t.tgrelid
              WHERE d.classoid = 'pg_trigger'::regclass AND c.relnamespace = src_oid ORDER BY c.relname, t.tgname LOOP
        n := n + 1; o_ord := n; o_stmt := r.stmt;
        RETURN NEXT;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON %s %I.%I(%s) IS %L', CASE p.prokind WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END,
                           dst, p.proname, pg_get_function_identity_arguments(p.oid), d.description) AS stmt
               FROM pg_description d JOIN pg_proc p ON p.oid = d.objoid
              WHERE d.classoid = 'pg_proc'::regclass AND p.pronamespace = src_oid ORDER BY p.proname LOOP
        n := n + 1; o_ord := n; o_stmt := r.stmt;
        RETURN NEXT;
    END LOOP;
END
$stmts$;

-- The recipe of the template. Empty until record_tenant_baseline_recipe replaces
-- it; clone_tenant_structure then takes the path that reads the catalog.
CREATE OR REPLACE FUNCTION elitea_runtime.tenant_baseline_recipe()
RETURNS TABLE (o_ord integer, o_stmt text, o_guard_table text, o_guard_trigger text)
LANGUAGE sql
STABLE
SET search_path = pg_catalog, pg_temp
AS $recipe$
    SELECT NULL::integer, NULL::text, NULL::text, NULL::text WHERE false
$recipe$;

-- Writes the statements that copy the template into the body of
-- tenant_baseline_recipe(). The statements are made for a target that is not a
-- schema name (elitea_clone_target); the copy puts the real name in its place.
-- Returns the number of statements. Run by the conversion after it copies the
-- template, and below for an installation that is converted already.
CREATE OR REPLACE FUNCTION elitea_runtime.record_tenant_baseline_recipe()
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $record$
DECLARE
    template CONSTANT text := 'elitea_tenant_baseline';
    rows_sql text;
    n integer;
BEGIN
    SELECT count(*),
           string_agg(format('(%s, %L, %L, %L)', s.o_ord, s.o_stmt, s.o_guard_table, s.o_guard_trigger), E',\n' ORDER BY s.o_ord)
      INTO n, rows_sql
      FROM elitea_runtime.tenant_clone_statements(template, 'elitea_clone_target') AS s;
    IF n = 0 THEN
        RAISE EXCEPTION 'record_tenant_baseline_recipe: the template makes no statements';
    END IF;
    -- A NULL in a VALUES list takes the type of the other rows: the first row
    -- is a CREATE SCHEMA, with no guard, so the columns are typed by a cast.
    EXECUTE format($f$
CREATE OR REPLACE FUNCTION elitea_runtime.tenant_baseline_recipe()
RETURNS TABLE (o_ord integer, o_stmt text, o_guard_table text, o_guard_trigger text)
LANGUAGE sql
STABLE
SET search_path = pg_catalog, pg_temp
AS %L$f$, 'SELECT v.a::integer, v.b::text, v.c::text, v.d::text FROM (VALUES ' || rows_sql || ') AS v (a, b, c, d)');
    RETURN n;
END
$record$;

-- The copy. When src is the template and a recipe is recorded, the recorded
-- statements run, and the catalog is not read: the time of a copy does not depend
-- on how many projects there are. Anything else makes the statements and runs
-- them, as the function always did.
CREATE OR REPLACE FUNCTION elitea_runtime.clone_tenant_structure(src text, dst text) RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $clone$
DECLARE
    r record;
    checks text := current_setting('check_function_bodies');
    recorded boolean := false;
    dst_oid oid;
BEGIN
    IF to_regnamespace(quote_ident(src)) IS NULL THEN
        RAISE EXCEPTION 'clone_tenant_structure: the schema % does not exist', src USING ERRCODE = '3F000';
    END IF;
    IF dst IS NULL OR dst = src THEN
        RAISE EXCEPTION 'clone_tenant_structure: % is not a target schema', dst USING ERRCODE = '22023';
    END IF;
    -- Only a target that exists can hold something, and only that case reads
    -- the catalog by namespace.
    dst_oid := to_regnamespace(quote_ident(dst));
    IF dst_oid IS NOT NULL THEN
        IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = dst_oid) THEN
            RAISE EXCEPTION 'clone_tenant_structure: the schema % is not empty', dst USING ERRCODE = '42P06';
        END IF;
    END IF;
    IF src = 'elitea_tenant_baseline' THEN
        recorded := EXISTS (SELECT 1 FROM elitea_runtime.tenant_baseline_recipe());
    END IF;

    PERFORM set_config('check_function_bodies', 'off', true);
    IF recorded THEN
        FOR r IN SELECT t.o_stmt, t.o_guard_table, t.o_guard_trigger FROM elitea_runtime.tenant_baseline_recipe() t ORDER BY t.o_ord LOOP
            -- A trigger that an event trigger of the database put on the new table is there already.
            IF r.o_guard_table IS NOT NULL AND EXISTS (
                SELECT 1 FROM pg_trigger x
                 WHERE x.tgrelid = to_regclass(format('%I.%I', dst, r.o_guard_table)) AND x.tgname = r.o_guard_trigger) THEN
                CONTINUE;
            END IF;
            EXECUTE replace(r.o_stmt, 'elitea_clone_target', dst);
        END LOOP;
    ELSE
        FOR r IN SELECT t.o_stmt, t.o_guard_table, t.o_guard_trigger FROM elitea_runtime.tenant_clone_statements(src, dst) t ORDER BY t.o_ord LOOP
            IF r.o_guard_table IS NOT NULL AND EXISTS (
                SELECT 1 FROM pg_trigger x
                 WHERE x.tgrelid = to_regclass(format('%I.%I', dst, r.o_guard_table)) AND x.tgname = r.o_guard_trigger) THEN
                CONTINUE;
            END IF;
            EXECUTE r.o_stmt;
        END LOOP;
    END IF;
    PERFORM set_config('check_function_bodies', checks, true);
END
$clone$;

-- An installation that is converted already: record the recipe of its template,
-- and let create_tenant_schema ask for the schema before it reads the catalog.
DO $migration$
DECLARE
    def text;
    old CONSTANT text := E'    IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(schema_name)) AND c.relkind = ''r'') THEN\n        RETURN;\n    END IF;';
    new CONSTANT text := E'    -- The catalog is read by namespace only when the schema exists: that read has no index.\n    IF to_regnamespace(quote_ident(schema_name)) IS NOT NULL THEN\n        IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(schema_name)) AND c.relkind = ''r'') THEN\n            RETURN;\n        END IF;\n    END IF;';
BEGIN
    IF to_regnamespace('elitea_tenant_baseline') IS NULL THEN
        RETURN;
    END IF;
    PERFORM elitea_runtime.record_tenant_baseline_recipe();
    SELECT pg_get_functiondef(p.oid) INTO def FROM pg_proc p WHERE p.oid = to_regprocedure('public.create_tenant_schema(text)');
    IF def IS NOT NULL AND position('elitea_runtime.clone_tenant_structure' IN def) > 0 AND position(old IN def) > 0 THEN
        EXECUTE replace(def, old, new);
    END IF;
END
$migration$;
