-- 0431_execution_platform_upgrade_cancel_reason.sql — a run that the switch
-- to GUIDs ends says so (ADR-0068, story 21, issue 4481).
--
-- "elitea-migrate switch" cancels every open or paused run, by the update of the
-- kill switch, because their frozen input holds numbers that nothing may read
-- after the switch. The cancel now also records cancel_reason platform_upgrade,
-- which the cancellation projection turns into the terminal failure frame
-- PLATFORM_UPGRADED ("the platform was upgraded, you can start it again"), as
-- cap_reached (0201), the approval outcomes (0211) and execution_suspended
-- (0384) already do. The durable outcome stays CANCELLED.
--
-- NUMBER. Taken on the integration branch of ADR-0068; it must be renumbered to
-- the next free number when the branch merges. The runner applies every version
-- the ledger does not hold, so a gap costs nothing.
--
-- LOCKING. The CHECK is replaced as 0384 replaced it: one scan of
-- execution_jobs under the ALTER's lock. Every existing value is one the old
-- CHECK admitted, which the new one admits too, so the scan cannot fail.

DO $$
BEGIN
    ALTER TABLE elitea_runtime.execution_jobs
        DROP CONSTRAINT IF EXISTS execution_jobs_cancel_reason_known;
    ALTER TABLE elitea_runtime.execution_jobs
        ADD CONSTRAINT execution_jobs_cancel_reason_known
        CHECK (cancel_reason IS NULL OR cancel_reason IN (
            'cap_reached', 'approval_required_unattended', 'approval_timed_out',
            'execution_suspended', 'platform_upgrade'));
END
$$;
