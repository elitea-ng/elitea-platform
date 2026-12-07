-- 0337_audit_export_checkpoints.sql — what each sink's last signed chain
-- checkpoint vouched for (ADR-0058 decision 6 "Gap detection at the
-- receiver", story E4.8b, issue 2663).
--
--   elitea_runtime.audit_export_checkpoints
--                     one row per (stream, sink, cursor partition): the
--                     delivery_seq high-water mark, chain length and head
--                     hash and chain status the sink's last checkpoint of
--                     that partition carried, the checkpoint's own
--                     delivery_seq and when it was sent. The relay sends a
--                     new checkpoint once an hour only for a partition whose
--                     values differ from this row, and writes the row in the
--                     same transaction that advances the sink's delivery_seq
--                     counter past the checkpoint. It holds no key, no
--                     signature and no event content: the signature is made
--                     per send with the mounted signing key.
--
-- Its own table, not columns of audit_export_cursors: a checkpoint belongs
-- to a partition of a chain, and a later source (security_audit, the run
-- partitions) has no cursor row per partition. Rows go with their sink
-- (ON DELETE CASCADE). Idempotent. Tolerates a database without the sink
-- records of 0305 (nothing to checkpoint). No BEGIN/COMMIT: the ledgered
-- runner wraps the file.

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RAISE NOTICE '0337: elitea_runtime.audit_export_sinks absent (shared 0305), no checkpoint state';
    RETURN;
END IF;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_checkpoints (
    stream            text NOT NULL CHECK (stream ~ '^[a-z_]{1,64}$'),
    sink_id           uuid NOT NULL REFERENCES elitea_runtime.audit_export_sinks (id) ON DELETE CASCADE,
    partition_key     text NOT NULL CHECK (length(partition_key) <= 200),
    delivery_seq_high bigint NOT NULL CHECK (delivery_seq_high >= 0),
    length            bigint CHECK (length IS NULL OR length >= 1),
    head_hash         bytea CHECK (head_hash IS NULL OR octet_length(head_hash) = 32),
    chain_status      text CHECK (chain_status IS NULL OR length(chain_status) <= 128),
    delivery_seq      bigint NOT NULL CHECK (delivery_seq >= 1),
    checkpoint_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (stream, sink_id, partition_key),
    CHECK ((length IS NULL) = (head_hash IS NULL))
);

COMMENT ON TABLE elitea_runtime.audit_export_checkpoints IS
    'What each sink''s last signed chain.checkpoint of a partition vouched for (ADR-0058 E4.8b, issue 2663). No key material, no signature.';
END
$$;
