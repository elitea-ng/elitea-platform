-- 0312_signal_export_and_expiry_losses.sql — the signal stream's dead-letter
-- class and the loss ledger of expiry before export (ADR-0058 decision 6,
-- issues #2335 E0.8a and #2396 E4.9).
--
--   audit_export_dead_letter_classes  one row: the security_signal relay
--                             stream (E0.8a) follows the security_signal
--                             retention class (shared 0300). Until this row
--                             existed the dead-letter sweep kept such rows on
--                             purpose (0310).
--
--   audit_export_expiry_losses  one row per sink each time a retention
--                             delete outran that sink: rows of a stream that
--                             had expired, that the sink (enabled) had not
--                             received, and that the sweeper deleted anyway
--                             once the export grace had passed
--                             (main.auditExport.expiryGrace). Written by the
--                             sweeper in the SAME transaction as the delete
--                             (elitea-scheduler for admin_audit and
--                             security_signal, elitea-main for run_steps), so
--                             a loss is never silent and needs no call from
--                             the scheduler to Main.
--     stream                  admin_audit, run_steps or security_signal.
--     sink_id, sink_name      the sink record (0305) at the time of the
--                             loss. No foreign key: the loss outlives the
--                             record.
--     rows                    the exact number of rows deleted beyond the
--                             sink's position (counted by the delete itself).
--     oldest_at, newest_at    the time range of the lost rows (their event,
--                             step or record time).
--     recorded_at             when the delete committed.
--     signalled_at            set by elitea-main's loss monitor in the
--                             transaction that raises platform.export_degraded
--                             for the row and counts it in
--                             elitea_audit_export_expired_unexported_total;
--                             NULL while the row waits for it. The partial
--                             index serves the monitor.
--
-- No personal data: stream, sink, counts and times only.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

INSERT INTO elitea_runtime.audit_export_dead_letter_classes (stream, data_class)
VALUES ('security_signal', 'security_signal')
ON CONFLICT (stream) DO NOTHING;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_expiry_losses (
    id           bigserial PRIMARY KEY,
    stream       text NOT NULL CHECK (stream ~ '^[a-z_]{1,64}$'),
    sink_id      uuid NOT NULL,
    sink_name    text NOT NULL CHECK (sink_name ~ '^[a-z0-9_]{1,64}$'),
    rows         bigint NOT NULL CHECK (rows > 0),
    oldest_at    timestamptz NOT NULL,
    newest_at    timestamptz NOT NULL,
    recorded_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    signalled_at timestamptz,
    CHECK (oldest_at <= newest_at)
);

COMMENT ON TABLE elitea_runtime.audit_export_expiry_losses IS
    'Rows retention deleted before an enabled export sink received them, per sink and delete (migration 0312, issue 2396).';

CREATE INDEX IF NOT EXISTS audit_export_expiry_losses_unsignalled
    ON elitea_runtime.audit_export_expiry_losses (id)
    WHERE signalled_at IS NULL;
