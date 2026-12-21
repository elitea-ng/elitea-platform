-- 0398_external_wait_check_requests.sql — Check now and the webhook re-check
-- (ADR-0045 Amendment 1, A1.7 and A1.8; issues 4122 and 4123).
--
-- Two timestamps, and nothing else:
--
--   * external_waits.check_requested_at is when a person last pressed Check
--     now on this wait. The route answers 429 inside one minute of it, and the
--     compare-and-set that writes it is what makes the limit hold across
--     replicas.
--   * external_condition_targets.recheck_requested_at is when the optional
--     webhook last moved this target's next poll to now. The webhook moves it
--     at most once per 30 seconds per target, by the same compare-and-set.
--
-- Neither column decides a wait. They only schedule or refuse a poll; the
-- outbound poll stays the one source of truth. No permission.
ALTER TABLE elitea_runtime.external_waits
    ADD COLUMN IF NOT EXISTS check_requested_at TIMESTAMPTZ;
ALTER TABLE elitea_runtime.external_condition_targets
    ADD COLUMN IF NOT EXISTS recheck_requested_at TIMESTAMPTZ;

COMMENT ON COLUMN elitea_runtime.external_waits.check_requested_at IS
    'When a person last pressed Check now on this wait (at most once a minute, A1.8).';
COMMENT ON COLUMN elitea_runtime.external_condition_targets.recheck_requested_at IS
    'When the optional webhook last moved this target''s next poll to now (at most once per 30 seconds, A1.7).';
