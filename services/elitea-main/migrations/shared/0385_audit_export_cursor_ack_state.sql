-- 0385_audit_export_cursor_ack_state.sql — the in-flight acknowledgement
-- state of a Splunk HEC sink (ADR-0058 decision 6 "Delivery, per sink type",
-- story E4.7, issue 2394).
--
--   audit_export_cursors.ack_state
--       NULL, or the batch a splunk_hec sink with ack: required sent and
--       the indexer has not acknowledged yet: the HEC channel id, the ack
--       ids, the time it was sent, the ids already read true, and the
--       events it covers (their count, a key over their event ids and
--       delivery_seq values, the first and last delivery_seq). The position
--       does not move until every ack id was read true; the compare-and-set
--       that moves it clears the column. A restarted relay, on any replica,
--       resumes polling from it and, once the sink's ack_timeout has
--       passed, sends the batch again on a new channel (Splunk deletes a
--       status once true was read). It never holds the HEC token or any
--       other secret.
--
-- 0384 is claimed by an open pull request; a gap costs nothing (the runner
-- applies every version its ledger does not hold).
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

ALTER TABLE elitea_runtime.audit_export_cursors
    ADD COLUMN IF NOT EXISTS ack_state jsonb;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'audit_export_cursors_ack_state_check'
                      AND conrelid = 'elitea_runtime.audit_export_cursors'::regclass) THEN
        ALTER TABLE elitea_runtime.audit_export_cursors
            ADD CONSTRAINT audit_export_cursors_ack_state_check
            CHECK (ack_state IS NULL
                   OR (jsonb_typeof(ack_state) = 'object' AND octet_length(ack_state::text) <= 65536));
    END IF;
END
$$;

COMMENT ON COLUMN elitea_runtime.audit_export_cursors.ack_state IS
    'The batch a splunk_hec sink with ack: required sent and the indexer has not acknowledged yet (channel, ack ids, sent time, covered events). Cleared when the position moves. Never a secret (ADR-0058 E4.7, issue 2394).';
