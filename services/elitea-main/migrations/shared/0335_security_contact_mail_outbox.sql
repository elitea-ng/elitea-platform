-- 0335_security_contact_mail_outbox.sql — the out-of-band security contact
-- mail of floor-type signals (ADR-0058 decision 2 "security contact", story
-- E0.15b, issue #2641).
--
--   security_contact_mail_outbox  one row per new ledger row of a floor type
--                             (platform.control_disabled and the other types
--                             IsFloorType names), written by ingest in the
--                             transaction of the ledger row, and only while
--                             main.securitySignals.securityContact is set. A
--                             coalesced repeat writes no ledger row and so no
--                             mail row: only the first row of a window mails.
--                             A dispatcher in elitea-main leases due rows
--                             (claimed_until, FOR UPDATE SKIP LOCKED),
--                             commits, sends one mail per row, and deletes a
--                             row only after its mail was sent. A failed send
--                             is retried after a growing lease, up to
--                             max_attempts in code, then dropped and counted.
--                             Never before the signal committed; one replica
--                             at a time per row.
--
-- No personal data and no content: the ledger row id, the event id, the
-- type, the severity, the time and the project id. No label, no actor, no
-- target. A row lives until its mail is sent or its attempts run out; a
-- deployment that unsets the contact keeps no new rows, and a row left from
-- before is deleted by the next pass of a replica with the contact set, or
-- stays inert.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_contact_mail_outbox (
    id          bigserial PRIMARY KEY,
    signal_id   bigint NOT NULL CHECK (signal_id >= 1),
    event_id    uuid NOT NULL,
    signal_type text NOT NULL CHECK (
                    length(signal_type) <= 128
                    AND signal_type ~ '^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$'),
    severity    text NOT NULL CHECK (severity IN ('info', 'low', 'medium', 'high', 'critical')),
    occurred_at timestamptz NOT NULL,
    project_id  bigint NOT NULL CHECK (project_id >= 0),
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- attempts counts the sends tried; claimed_until is the lease of the
    -- replica sending it (NULL: due now).
    attempts      integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    claimed_until timestamptz,
    CONSTRAINT security_contact_mail_outbox_signal_key UNIQUE (signal_id)
);

COMMENT ON TABLE elitea_runtime.security_contact_mail_outbox IS
    'Floor-type ledger rows waiting for the out-of-band security contact mail (ADR-0058 E0.15b, issue 2641). Ids and enumerations only, no content; a row is deleted once its mail is sent or its attempts run out.';
