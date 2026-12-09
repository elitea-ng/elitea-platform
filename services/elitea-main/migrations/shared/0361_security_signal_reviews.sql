-- 0361_security_signal_reviews.sql — the triage history of the security
-- signals (ADR-0058 decision 7 and decision 9, story E5.5a, issue 2407).
--
--   elitea_runtime.security_signal_reviews
--       Append-only: one row per review or response action on one signal.
--       The current state of a signal is its newest row (the largest id);
--       a signal with no row is `new`. The application never updates or
--       deletes a row; only erasure (below) and the ledger's retention
--       (elitea-scheduler, securitysignalretention: an expired epoch's
--       rows and a deleted project's partition) change them.
--
--       signal_id          the ledger row id (security_signals.id). No
--                          foreign key: the ledger is append-only and its
--                          retention deletes rows on its own schedule, and
--                          each retention batch deletes the reviews of the
--                          rows it deletes in the same statement.
--       project_id         the signal's project; NULL for the platform
--                          partition
--       state              acknowledged, resolved or false_positive
--       reason_code        expected_activity, test_traffic, detector_error,
--                          confirmed_abuse or other; NULL on an action row
--                          that gave none
--       note               optional free text, at most 500 characters. It
--                          must hold no personal data (the form says so);
--                          the account delete clears the notes on the
--                          signals that name the deleted person
--                          (securitysignal.Eraser)
--       action             the response the row records: suspend_agent,
--                          open_user or false_positive; NULL for a review
--       suspension_id      the kill switch suspension suspend_agent created
--       reviewer_user_id   the reviewer, an administrator acting in a role,
--                          while the account exists; the account delete
--                          sets it NULL and writes reviewer_surrogate
--                          (securitysignal.ReplaceReviewerWithSurrogate)
--       reviewer_surrogate the reviewer's subject surrogate after the
--                          account was deleted
--
-- No permission: security.signals.review is shared 0327's. No grant.
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_reviews (
    id                  bigserial PRIMARY KEY,
    signal_id           bigint NOT NULL CHECK (signal_id > 0),
    project_id          bigint CHECK (project_id IS NULL OR project_id > 0),
    state               text NOT NULL
                        CHECK (state IN ('acknowledged', 'resolved', 'false_positive')),
    reason_code         text
                        CHECK (reason_code IS NULL OR reason_code IN
                               ('expected_activity', 'test_traffic', 'detector_error', 'confirmed_abuse', 'other')),
    note                text CHECK (note IS NULL OR char_length(note) <= 500),
    action              text
                        CHECK (action IS NULL OR action IN ('suspend_agent', 'open_user', 'false_positive')),
    suspension_id       bigint,
    reviewer_user_id    bigint CHECK (reviewer_user_id IS NULL OR reviewer_user_id > 0),
    reviewer_surrogate  uuid,
    created_at          timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- The current state of a signal: its newest row.
CREATE INDEX IF NOT EXISTS security_signal_reviews_signal
    ON elitea_runtime.security_signal_reviews (signal_id, id DESC);

-- The account delete finds a reviewer's rows.
CREATE INDEX IF NOT EXISTS security_signal_reviews_reviewer
    ON elitea_runtime.security_signal_reviews (reviewer_user_id)
    WHERE reviewer_user_id IS NOT NULL;
