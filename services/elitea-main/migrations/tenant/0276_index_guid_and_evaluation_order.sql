-- 0276_index_guid_and_evaluation_order.sql — a GUID for every index of a toolkit,
-- and an internal order for two evaluation tables (ADR-0068, epic 4672, issues
-- 4681 and 4680).
--
-- Tenant 0274 left index_meta out as a journal row. It is an object: the API
-- lists the indexes of a toolkit with their id, and reads, changes and deletes
-- one by it. So the table gets the same column as every other object: a random
-- UUID version 4, unique, never null, with a default, so that an insert that does
-- not name it gets one. The switch then makes it the id.
--
-- The column is added with a volatile default: PostgreSQL writes the table once
-- and no row is ever without a GUID. The table holds one row for each index, so
-- the ACCESS EXCLUSIVE lock is short; lock_timeout bounds the wait.
--
-- The rows of eval_human_scores and monitoring_turn_results are read in the order
-- they were written: the newest human score is the one in force. Tenant 0274 gave
-- them a GUID and no seq, so they get one here, made as 0274 makes it: a generated
-- column that then loses its expression, which fires no trigger (the scores
-- refuse an UPDATE).
--
-- IDEMPOTENT: a table that has the column, a schema without the table, and a
-- table whose id is no number any more have nothing to alter. No permission.
-- No BEGIN/COMMIT.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_rel  regclass := to_regclass('index_meta');
    v_type regtype;
BEGIN
    IF v_rel IS NULL
       OR (SELECT c.relnamespace::regnamespace::text FROM pg_class AS c WHERE c.oid = v_rel) <> quote_ident(current_schema()) THEN
        RETURN;
    END IF;
    SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
     WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
    IF v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype) THEN
        RETURN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                    WHERE attrelid = v_rel AND attname = 'uuid' AND attnum > 0 AND NOT attisdropped) THEN
        EXECUTE format('ALTER TABLE %s ADD COLUMN uuid uuid NOT NULL DEFAULT gen_random_uuid()', v_rel);
    END IF;
    EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS index_meta_uuid_key ON %s (uuid)', v_rel);
END
$$;

DO $$
DECLARE
    v_table  text;
    v_rel    regclass;
    v_schema name;
    v_name   name;
    v_type   regtype;
    v_max    bigint;
    v_seq    text;
BEGIN
    FOREACH v_table IN ARRAY ARRAY['eval_human_scores', 'monitoring_turn_results'] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        SELECT n.nspname, c.relname INTO v_schema, v_name
          FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace WHERE c.oid = v_rel;
        CONTINUE WHEN v_schema <> current_schema();
        SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
         WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
        CONTINUE WHEN v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype);
        CONTINUE WHEN EXISTS (SELECT 1 FROM pg_attribute
                               WHERE attrelid = v_rel AND attname = 'seq' AND attnum > 0 AND NOT attisdropped);
        EXECUTE format('ALTER TABLE %s ADD COLUMN seq bigint GENERATED ALWAYS AS (id::bigint) STORED NOT NULL', v_rel);
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq DROP EXPRESSION', v_rel);
        v_seq := format('%I.%I', v_schema, v_name || '_seq_seq');
        EXECUTE format('CREATE SEQUENCE IF NOT EXISTS %s AS bigint OWNED BY %I.%I.seq', v_seq, v_schema, v_name);
        EXECUTE format('SELECT max(seq) FROM %s', v_rel) INTO v_max;
        IF v_max IS NULL THEN
            PERFORM setval(v_seq::regclass, 1, false);
        ELSE
            PERFORM setval(v_seq::regclass, v_max, true);
        END IF;
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq SET DEFAULT nextval(%L::regclass)', v_rel, v_seq);
        EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (seq)', v_name || '_seq_key', v_rel);
        EXECUTE format('COMMENT ON COLUMN %s.seq IS %L', v_rel,
                       'Internal order, not an id, never sent. The number the row had before the switch to GUIDs; a new row takes the next value.');
    END LOOP;
END
$$;
