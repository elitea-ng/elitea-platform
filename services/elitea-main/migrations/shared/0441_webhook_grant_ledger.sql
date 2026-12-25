-- 0441_webhook_grant_ledger.sql — the approval ledger accepts the reason
-- webhook_grant, and names the webhook and the target of the call
-- (ADR-0069 decision 14.2 rule 9; stories 11 and 13 of epic 4546, issues 4560
-- and 4588).
--
-- A run that a webhook with a grant starts may use a tool that the owner named
-- without asking. Each use is one ledger decision row, as for the grant a person
-- starts (0221), with three differences:
--
--   reason        webhook_grant, not unattended_grant.
--   grant_id      the id of the row of inbound_webhook_grants (the project's
--                 tenant schema), not the id of a run chain.
--   webhook_id    the webhook the grant belongs to.
--   call_target   the place the call was made to, where the tool has one (a
--                 repository, a project, an issue), so that a send to a place an
--                 outsider can read can be found afterwards. Bounded text.
--
-- The CHECK of 0315 tied a grant id to the reason unattended_grant and nothing
-- else. It now accepts the two reasons and still refuses a grant id with any
-- other reason. A second CHECK ties webhook_id and call_target to the new
-- reason, and the new reason to a grant id and a webhook id, so a row cannot
-- say "a webhook grant" without naming both.
--
-- No permission. Additive and idempotent. No BEGIN/COMMIT: the ledgered runner
-- wraps the file.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.approval_ledger') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE elitea_runtime.approval_ledger
        ADD COLUMN IF NOT EXISTS webhook_id uuid,
        ADD COLUMN IF NOT EXISTS call_target text;

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_grant;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_grant CHECK (
            grant_id IS NULL
            OR (COALESCE(reason IN ('unattended_grant', 'webhook_grant'), false)
                AND actor_kind IN ('user', 'erased')
                AND phase = 'decision'));

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_webhook_grant;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_webhook_grant CHECK (
            (reason IS DISTINCT FROM 'webhook_grant'
                AND webhook_id IS NULL AND call_target IS NULL)
            OR (reason = 'webhook_grant' AND grant_id IS NOT NULL AND webhook_id IS NOT NULL));

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_call_target_size;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_call_target_size CHECK (
            call_target IS NULL OR char_length(call_target) <= 512);
END
$$;

CREATE INDEX IF NOT EXISTS approval_ledger_webhook
    ON elitea_runtime.approval_ledger (webhook_id)
    WHERE webhook_id IS NOT NULL;

COMMENT ON COLUMN elitea_runtime.approval_ledger.webhook_id IS
    'The inbound webhook whose grant answered this approval in advance (reason webhook_grant). NULL for every other row.';
COMMENT ON COLUMN elitea_runtime.approval_ledger.call_target IS
    'The target of the call a webhook grant approved (a repository, a project, an issue), where the tool has one. At most 512 characters.';
