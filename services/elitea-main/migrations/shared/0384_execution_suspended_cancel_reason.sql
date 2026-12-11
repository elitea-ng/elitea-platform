-- 0384_execution_suspended_cancel_reason.sql — a run that a suspension
-- cancels says so (issue 2681, ADR-0058 E6.9, decision 10).
--
-- A new suspension cancels the in-flight runs it covers by setting their
-- desired state to CANCELLED (execution_suspensions.go), the same cancel a
-- person's Stop uses, so the run ended as a quiet `cancelled`. The cancel
-- now also records cancel_reason execution_suspended, which the
-- cancellation projection turns into the terminal failure frame
-- EXECUTION_SUSPENDED with the `suspended` blocked notice, as cap_reached
-- (0201) and the approval outcomes (0211) already do. The durable outcome
-- stays CANCELLED.
--
-- The value names no scope: which suspension covered the run stays in the
-- suspension's row and its security signal.
--
-- LOCKING. The CHECK is replaced as 0211 replaced it: one scan of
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
            'execution_suspended'));
END
$$;
