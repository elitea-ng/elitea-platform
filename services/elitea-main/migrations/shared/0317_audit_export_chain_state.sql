-- 0317_audit_export_chain_state.sql — the export's chain continuity check
-- (ADR-0058 decision 6 "Gap detection at the receiver", issue #2395 E4.8a).
--
--   audit_export_cursors.last_chain_sequence, last_chain_hash
--                             the chain sequence and hash of the last row a
--                             sink settled, written in the same
--                             compare-and-set that moves the position. Only
--                             where one position covers one chain
--                             (admin_audit, each signal ledger partition);
--                             NULL elsewhere and until the first batch after
--                             this file. The relay checks the next row's
--                             prev_hash against it: the hash the sink
--                             already received.
--   audit_export_chain_state  one row per chain break, or per position the
--                             relay cannot vouch for, per stream and chain
--                             partition (not per sink: a break belongs to
--                             the chain). The insert is the decision: the
--                             first inserter raises platform.chain_broken
--                             (signal_raised; a refused signal is raised by
--                             a later batch),
--                             every later pass, sink or replica finds the
--                             row. status broken marks every later event of
--                             the partition with chain.status
--                             broken_since=<sequence>; status unverifiable
--                             (an epoch link that is unsigned, signed with a
--                             key the relay does not hold, or that closes a
--                             pruned epoch) marks the events of that epoch
--                             with unverifiable_since=<sequence> and raises
--                             nothing. since_epoch is the signal ledger's
--                             epoch (0 on the other streams), since its
--                             sequence restarts every epoch. The key lets a
--                             partition break again after a re-anchor
--                             (E4.15a adds the acknowledgement column).
--
-- The export no longer stops on a break: it keeps sending and marks.
--
-- No personal data: a stream name, a chain partition (a project id, "0" or
-- "run:<run id>"), positions and a signal event id. Nullable columns with no
-- default and a new empty table are catalogue changes: no row is rewritten.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

ALTER TABLE elitea_runtime.audit_export_cursors
    ADD COLUMN IF NOT EXISTS last_chain_sequence bigint,
    ADD COLUMN IF NOT EXISTS last_chain_hash bytea;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'audit_export_cursors_last_chain_check'
                      AND conrelid = 'elitea_runtime.audit_export_cursors'::regclass) THEN
        ALTER TABLE elitea_runtime.audit_export_cursors
            ADD CONSTRAINT audit_export_cursors_last_chain_check
            CHECK ((last_chain_sequence IS NULL) = (last_chain_hash IS NULL)
                   AND (last_chain_sequence IS NULL OR last_chain_sequence >= 1)
                   AND (last_chain_hash IS NULL OR octet_length(last_chain_hash) = 32))
            NOT VALID;
    END IF;
END
$$;

COMMENT ON COLUMN elitea_runtime.audit_export_cursors.last_chain_sequence IS
    'Chain sequence of the last settled row where one position covers one chain (ADR-0058 E4.8a); NULL otherwise.';
COMMENT ON COLUMN elitea_runtime.audit_export_cursors.last_chain_hash IS
    'Chain hash of the last settled row, the anchor of the next batch''s link check (ADR-0058 E4.8a).';

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_chain_state (
    stream                text NOT NULL CHECK (stream ~ '^[a-z_]{1,64}$'),
    partition_key         text NOT NULL CHECK (length(partition_key) BETWEEN 1 AND 200),
    status                text NOT NULL DEFAULT 'broken' CHECK (status IN ('broken', 'unverifiable')),
    since_epoch           bigint NOT NULL DEFAULT 0 CHECK (since_epoch >= 0),
    broken_since_sequence bigint NOT NULL CHECK (broken_since_sequence >= 1),
    detected_at           timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- The platform.chain_broken event id (deterministic per position);
    -- NULL for an unverifiable position, which raises nothing.
    signal_event_id       text,
    -- The break's reason code (the signal's reason label); NULL for an
    -- unverifiable position.
    reason                text CHECK (reason IN ('link_mismatch', 'row_missing', 'epoch_link')),
    -- True once the transaction that stored the platform.chain_broken
    -- committed. A break recorded while the ingester refused the signal, or
    -- was not installed, stays false and a later batch raises it (same event
    -- id), so a recorded break never stays silent.
    signal_raised         boolean NOT NULL DEFAULT false,
    PRIMARY KEY (stream, partition_key, status, since_epoch, broken_since_sequence),
    CHECK ((status = 'broken') = (signal_event_id IS NOT NULL)),
    CHECK ((status = 'broken') = (reason IS NOT NULL)),
    CHECK (status = 'broken' OR NOT signal_raised)
);

COMMENT ON TABLE elitea_runtime.audit_export_chain_state IS
    'Chain breaks and unverifiable positions the audit export relay found (ADR-0058 E4.8a). The first inserter raises platform.chain_broken.';
