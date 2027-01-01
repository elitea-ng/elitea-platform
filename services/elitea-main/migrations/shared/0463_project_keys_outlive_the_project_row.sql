-- 0463_project_keys_outlive_the_project_row.sql — destroying a project key is
-- the last step of a project delete (ADR-0063, issue 4522).
--
-- Shared 0439 gave elitea_storage.project_keys a foreign key to centry.project
-- with ON DELETE CASCADE, so the key went in the transaction that deletes the
-- project row, before the files of the project were removed. The delete now
-- destroys the key itself, as the last step of its journal, after every step
-- that removes content is done, and only while no project with that id exists
-- (projectprovisioning, step key_shred). So the foreign key goes.
--
-- What keeps the guarantees of the foreign key:
--   - a read of an object of a deleted project fails at once: the read of a key
--     joins centry.project, so a project without a row has no key to read;
--   - a key is never made for a project that does not exist: the insert of the
--     first key reads the project row FOR KEY SHARE, which the delete of the row
--     waits for (internal/objectkeys, createKey).
-- A key row without its project row is therefore only a delete that has not
-- reached its last step. The step removes it and writes the record of it.
--
-- elitea_storage.key_shreds gets evidence_at: when the record outside the
-- database (the object in the bucket key-shreds and the audit event) was
-- written for that row. A step that died between the delete of the keys and the
-- record writes it on its next run; finished_at is set only after it, and after
-- the time that a process may still hold the key in memory.
--
-- closed_classes keeps its foreign key: it holds no key.
--
-- LOCKS. Dropping the foreign key takes SHARE ROW EXCLUSIVE on centry.project
-- and ACCESS EXCLUSIVE on project_keys until this file commits. The table is empty
-- or small and the statement does no scan, so that is milliseconds; lock_timeout
-- bounds the wait, and the runner repeats a run that hit it.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    fk name;
BEGIN
    -- By lookup, not by name: the switch to GUIDs moves this foreign key.
    FOR fk IN
        SELECT conname FROM pg_constraint
         WHERE conrelid = 'elitea_storage.project_keys'::regclass
           AND contype = 'f'
           AND confrelid = 'centry.project'::regclass
    LOOP
        EXECUTE format('ALTER TABLE elitea_storage.project_keys DROP CONSTRAINT %I', fk);
    END LOOP;
END
$$;

ALTER TABLE elitea_storage.key_shreds ADD COLUMN IF NOT EXISTS evidence_at timestamptz;

COMMENT ON COLUMN elitea_storage.key_shreds.evidence_at IS
    'When the record outside the database (the bucket object and the audit event) was written. NULL: still owed.';
COMMENT ON TABLE elitea_storage.project_keys IS
    'The keys of the projects. A row outlives its project row until the last step of the project delete destroys it (shared 0463); a read joins centry.project, so a project without a row has no readable key.';
