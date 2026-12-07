-- 0352_audit_chain_links.sql — the signed acknowledgement of an export chain
-- break, and the per-position record of which ones each sink received
-- (ADR-0058 section 6 "Export sinks", re-anchor; story E4.15a, issue 2571).
--
--   elitea_runtime.audit_chain_links
--                     one row per re-anchor: an operator stated that they
--                     saw a chain break of one stream partition and accept
--                     the chain from acknowledged_at_sequence on. The row is
--                     signed with the checkpoint key (the mounted Ed25519
--                     signing key; the key is never stored): signature
--                     covers the domain label elitea.audit.v1/chain.link and
--                     the stream's source, partition, since_epoch,
--                     break_sequence, acknowledged_at_epoch,
--                     acknowledged_at_sequence, reason, created_at and
--                     key_id, each length-prefixed (auditexport.LinkMessage).
--                     The acknowledger is a subject surrogate of
--                     elitea_runtime.security_signal_subjects (its uuid),
--                     never a user id (ADR-0058 decision 7): an erasure
--                     deletes the mapping row and the surrogate resolves to
--                     nobody. It is not signed, because a pseudonymous sink
--                     receives a pseudonym in its place. One link per break
--                     (UNIQUE): a new break after a re-anchor is a new row of
--                     audit_export_chain_state and gets its own link.
--                     since_epoch and acknowledged_at_epoch are the signal
--                     ledger's epochs (0 on the other streams), since its
--                     sequence restarts every epoch.
--   elitea_runtime.audit_export_chain_state.acknowledged_at_epoch,
--   acknowledged_at_sequence, link_id
--                     set by the re-anchor's transaction. A broken row with
--                     acknowledged_at_sequence NULL is open: every later
--                     event of the partition carries chain.status. Once set,
--                     events from the break to the acknowledged position
--                     keep the mark and events after it carry none, until a
--                     new break (a new row).
--   elitea_runtime.audit_export_cursors.last_link_id
--                     the id of the last chain.link event the sink settled
--                     for the position's partition (0: none). The relay
--                     sends every link above it ahead of the position's next
--                     batch, stamped with the sink's delivery_seq, and moves
--                     it in the same compare-and-set as the position.
--
-- No personal data beyond the surrogate (a reason is free text the form
-- says must hold none, as triage notes). New nullable columns, a constant
-- default and a new empty table are catalogue changes: no row is rewritten,
-- and no routine's column type changes (the cached-plan note of 0336 does
-- not apply). Additive and idempotent. Tolerates a database without the
-- chain state of 0320 or the cursors (then only what exists is changed). No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_chain_links (
    id                        bigserial PRIMARY KEY,
    stream                    text NOT NULL CHECK (stream ~ '^[a-z_]{1,64}$'),
    partition_key             text NOT NULL CHECK (length(partition_key) BETWEEN 1 AND 200),
    since_epoch               bigint NOT NULL DEFAULT 0 CHECK (since_epoch >= 0),
    break_sequence            bigint NOT NULL CHECK (break_sequence >= 1),
    acknowledged_at_epoch     bigint NOT NULL DEFAULT 0 CHECK (acknowledged_at_epoch >= 0),
    acknowledged_at_sequence  bigint NOT NULL CHECK (acknowledged_at_sequence >= 1),
    acknowledged_by_surrogate uuid NOT NULL,
    reason                    text NOT NULL CHECK (length(reason) BETWEEN 1 AND 500),
    key_id                    text NOT NULL CHECK (length(key_id) BETWEEN 1 AND 128),
    signature                 bytea NOT NULL CHECK (octet_length(signature) = 64),
    created_at                timestamptz NOT NULL,
    UNIQUE (stream, partition_key, since_epoch, break_sequence),
    CHECK ((acknowledged_at_epoch, acknowledged_at_sequence) >= (since_epoch, break_sequence))
);

COMMENT ON TABLE elitea_runtime.audit_chain_links IS
    'Signed re-anchors of export chain breaks (ADR-0058 E4.15a, issue 2571). The acknowledger is a subject surrogate, never a user id; no key material.';

CREATE INDEX IF NOT EXISTS audit_chain_links_stream_partition
    ON elitea_runtime.audit_chain_links (stream, partition_key, id);

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_chain_state') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.audit_export_chain_state
        ADD COLUMN IF NOT EXISTS acknowledged_at_epoch bigint,
        ADD COLUMN IF NOT EXISTS acknowledged_at_sequence bigint,
        ADD COLUMN IF NOT EXISTS link_id bigint;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'audit_export_chain_state_ack_check'
                      AND conrelid = 'elitea_runtime.audit_export_chain_state'::regclass) THEN
        ALTER TABLE elitea_runtime.audit_export_chain_state
            ADD CONSTRAINT audit_export_chain_state_ack_check
            CHECK ((acknowledged_at_sequence IS NULL) = (link_id IS NULL)
                   AND (acknowledged_at_sequence IS NULL) = (acknowledged_at_epoch IS NULL)
                   AND (acknowledged_at_sequence IS NULL OR status = 'broken'))
            NOT VALID;
    END IF;
    COMMENT ON COLUMN elitea_runtime.audit_export_chain_state.acknowledged_at_sequence IS
        'Set by a re-anchor (ADR-0058 E4.15a): events after this position carry no chain.status; NULL while the break is open.';
END IF;

IF to_regclass('elitea_runtime.audit_export_cursors') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.audit_export_cursors
        ADD COLUMN IF NOT EXISTS last_link_id bigint NOT NULL DEFAULT 0;
    COMMENT ON COLUMN elitea_runtime.audit_export_cursors.last_link_id IS
        'The last chain.link (elitea_runtime.audit_chain_links.id) the sink settled for this position (ADR-0058 E4.15a); 0: none.';
END IF;
END
$$;
