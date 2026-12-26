-- 0443_version_revision_origin.sql — who wrote a draft revision, and what the
-- apply of an agent file recorded (ADR-0070 decisions 5 and 9, issue 4565).
--
-- origin
--   'edit' for a save in the editor or through the API (every row that exists
--   today), 'apply' for a revision written by the apply of an agent file.
--
-- apply_record
--   Set exactly when origin is 'apply'. A JSON object: the digest (SHA-256,
--   hex) of the file that was applied, the plan the apply carried out, and
--   whether `force` and `allow_live` were passed. The digest is what the next
--   plan compares to say that the version was saved outside Git, and the rest
--   is the audit record of the apply. It holds no value of a secret: the plan
--   is paths and short values of the definition, and the file carries no
--   credential.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
    IF to_regclass('elitea_lifecycle.version_revisions') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE elitea_lifecycle.version_revisions
        ADD COLUMN IF NOT EXISTS origin text NOT NULL DEFAULT 'edit',
        ADD COLUMN IF NOT EXISTS apply_record jsonb;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
         WHERE conrelid = 'elitea_lifecycle.version_revisions'::regclass
           AND conname = 'version_revisions_origin_check'
    ) THEN
        ALTER TABLE elitea_lifecycle.version_revisions
            ADD CONSTRAINT version_revisions_origin_check
            CHECK (origin IN ('edit', 'apply')
                   AND (origin = 'apply') = (apply_record IS NOT NULL)
                   AND (apply_record IS NULL OR jsonb_typeof(apply_record) = 'object'));
    END IF;

    COMMENT ON COLUMN elitea_lifecycle.version_revisions.origin IS
        'ADR-0070: edit for a save by a person or a client, apply for the apply of an agent file.';
    COMMENT ON COLUMN elitea_lifecycle.version_revisions.apply_record IS
        'ADR-0070: for an apply, the digest of the applied file, the plan, and the force and allow_live flags. NULL otherwise.';
END
$$;
