-- 0444_approval_ledger_resolved_target.sql — the place a call goes to, on the
-- row of the approval ledger (ADR-0044 amendment 2, issue 4592).
--
-- resolved_target
--   The target of the call as the approval card shows it, for example
--   `github: acme/widgets`: the target the call named, else the default
--   target of the toolkit. NULL when the tool has no target or the toolkit
--   has no list. At most 512 characters. The pause row and the decision row
--   of one approval hold the same text. It is a record for a person who reads
--   the ledger; no rule reads it, and the approval policy gets no dimension
--   from it. The column `call_target` of 0442 stays for the use of a webhook
--   grant, which a CHECK ties to that reason.
--
-- No permission. Additive and idempotent. No BEGIN/COMMIT: the ledgered
-- runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
    IF to_regclass('elitea_runtime.approval_ledger') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE elitea_runtime.approval_ledger
        ADD COLUMN IF NOT EXISTS resolved_target text;

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_resolved_target_size;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_resolved_target_size CHECK (
            resolved_target IS NULL OR char_length(resolved_target) <= 512) NOT VALID;
    ALTER TABLE elitea_runtime.approval_ledger
        VALIDATE CONSTRAINT approval_ledger_resolved_target_size;

    COMMENT ON COLUMN elitea_runtime.approval_ledger.resolved_target IS
        'The target of the call as the approval card shows it (for example github: acme/widgets). NULL when the tool has no target. At most 512 characters.';
END
$$;
