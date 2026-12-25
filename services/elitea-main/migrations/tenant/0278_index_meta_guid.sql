-- 0278_index_meta_guid.sql — a GUID for every index of a toolkit (ADR-0068,
-- epic 4672, issue 4681).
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
