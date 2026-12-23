-- 0270_object_guids.sql — every chat, agent, agent version, toolkit, skill and
-- skill version has a GUID (issue 4470).
--
-- The six tables have a `uuid` column with a unique index and a random default,
-- but the column admits NULL, and a schema the legacy runtime built may lack
-- the default or the index. This file fills what is missing, then makes sure
-- that no NULL can be stored again.
--
-- THE ORDER, per table: fill the NULL values under row locks only; take the
-- table lock; set the default if there is none; fill what an insert added in
-- between; then forbid NULL. An insert that does not name the column gets the
-- default, so a server of the previous release keeps working.
--
-- A SMALL TABLE (up to 32 MB) gets NOT NULL, and its unique index if it has
-- none, here: that reads the table once, in milliseconds. A LARGER ONE would be
-- locked for as long as it is read, because the whole history of a project is
-- one transaction. It gets CHECK (uuid IS NOT NULL) NOT VALID instead, which
-- reads nothing and binds every later write. After the commit elitea-migrate
-- validates it without blocking readers or writers and turns it into NOT NULL
-- (internal/guids). In both cases no row without a GUID exists once this file
-- commits.
--
-- A table that is already complete is not locked at all. lock_timeout bounds
-- each wait, and the runner repeats a run that hit it.
--
-- No permission. IDEMPOTENT, and guarded on each table: a fixture tenant schema
-- without it has nothing to alter. No BEGIN/COMMIT.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_table   text;
    v_rel     regclass;
    v_notnull boolean;
    v_default boolean;
    v_unique  boolean;
    v_small   boolean;
    v_twice   boolean;
BEGIN
    FOREACH v_table IN ARRAY ARRAY['chat_conversations', 'applications', 'application_versions',
                                   'elitea_tools', 'skills', 'skill_versions'] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;

        IF NOT EXISTS (SELECT 1 FROM pg_attribute
                        WHERE attrelid = v_rel AND attname = 'uuid' AND attnum > 0 AND NOT attisdropped) THEN
            EXECUTE format('ALTER TABLE %s ADD COLUMN uuid uuid', v_rel);
        END IF;
        SELECT attnotnull, atthasdef INTO v_notnull, v_default
          FROM pg_attribute WHERE attrelid = v_rel AND attname = 'uuid' AND NOT attisdropped;
        SELECT EXISTS (SELECT 1 FROM pg_index AS i
                         JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
                        WHERE i.indrelid = v_rel AND i.indisunique AND i.indisvalid AND i.indnkeyatts = 1
                          AND i.indpred IS NULL AND a.attname = 'uuid') INTO v_unique;
        CONTINUE WHEN v_notnull AND v_default AND v_unique;

        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
        END IF;
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', v_rel);
        IF NOT v_default THEN
            EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET DEFAULT gen_random_uuid()', v_rel);
        END IF;
        v_small := pg_relation_size(v_rel) <= 32 * 1024 * 1024;
        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
            IF v_small THEN
                EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET NOT NULL', v_rel);
            ELSIF NOT EXISTS (SELECT 1 FROM pg_constraint
                               WHERE conrelid = v_rel AND conname = v_table || '_uuid_present') THEN
                EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (uuid IS NOT NULL) NOT VALID',
                               v_rel, v_table || '_uuid_present');
            END IF;
        END IF;
        IF NOT v_unique AND v_small THEN
            -- A GUID that two rows of the table share is settled after the
            -- commit (internal/guids), which then builds the index.
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s GROUP BY uuid HAVING count(*) > 1)', v_rel) INTO v_twice;
            IF NOT v_twice THEN
                EXECUTE format('CREATE UNIQUE INDEX %I ON %s (uuid)', v_table || '_guid_key', v_rel);
            END IF;
        END IF;
    END LOOP;
END
$$;
