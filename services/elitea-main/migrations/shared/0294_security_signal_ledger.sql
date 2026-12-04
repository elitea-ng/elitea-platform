-- 0294_security_signal_ledger.sql — the security signal ledger and its own
-- hash chain (ADR-0058 decision 4, story E0.2, issue 2326).
--
--   elitea_runtime.security_signal_heads
--       One row per chain partition: the platform partition '0' and one
--       partition per project (the project id). It holds the partition's
--       current epoch and that epoch's head (last_seq, last_hash). An append
--       inserts or locks this row, so two writers of one partition
--       serialise here and partition_seq has no gap. Epoch rotation
--       (E0.7a2) moves epoch on and restarts last_seq and last_hash.
--
--   elitea_runtime.security_signals
--       One row per stored signal. Main is the only writer
--       (internal/securitysignal). Each (partition, epoch) is its own chain:
--       partition_seq is 1, 2, 3 with no gap inside the epoch, and
--       hash = sha256(prev_hash || canonical), where canonical is the exact
--       bytes of the chained form (the signal, its actor surrogate, target,
--       correlation and the keyed digest of the client key). The queryable
--       columns repeat values of the chained form for the console, and the
--       verifier checks that they agree with it.
--
--       client_key is the clear client key of an access.* signal, with or
--       without a person (ADR-0058 decision 7: "Addresses appear only on
--       access.* signals"; owner decision of 2026-12-04; before it, only a
--       signal with no subject): a side column outside the chained form
--       (the chain covers its keyed digest), so a later sweeper can
--       truncate it to /24 or /48 with an UPDATE of that column only, and
--       a person's erasure nulls it on that person's rows. A truncated
--       address is still personal data.
--
-- APPEND-ONLY. An UPDATE that changes any column other than client_key is
-- refused (the run_steps shape of 0205). Every DELETE asks one function,
-- elitea_runtime.security_signal_row_deletable(partition, epoch), which this
-- file creates returning false, so every DELETE is refused. The cases that
-- may delete (an expired, unheld epoch: E0.7a2 and E0.7c; a recorded project
-- deletion: E0.16a) replace that function in their own migrations; no
-- trigger is rewritten. TRUNCATE is refused.
--
-- THE HEAD IS GUARDED TOO, because the verifier checks the current epoch's
-- length and last hash against it. An UPDATE may only advance the head by
-- one row in its epoch, or rotate it to the next epoch with an empty head
-- (E0.7a2). A DELETE asks elitea_runtime.security_signal_head_deletable
-- (partition), created here returning false (project deletion, E0.16a,
-- replaces it). TRUNCATE is refused.
--
-- Signals do NOT use elitea_runtime.security_audit_outbox: its durable store
-- refuses every delete and its canonical form holds the user id.
--
-- No foreign key to centry.project (0071, 0073 and 0098 say why). Not
-- range-partitioned. Indexes are created here on the new, empty table, never
-- CONCURRENTLY (the ledgered runner applies a file in one transaction).
--
-- Idempotent throughout. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_heads (
    partition   text PRIMARY KEY CHECK (partition ~ '^(0|[1-9][0-9]{0,18})$'),
    epoch       bigint NOT NULL DEFAULT 1 CHECK (epoch >= 1),
    last_seq    bigint NOT NULL DEFAULT 0 CHECK (last_seq >= 0),
    last_hash   bytea NOT NULL DEFAULT decode(repeat('00', 32), 'hex')
                CHECK (octet_length(last_hash) = 32),
    updated_at  timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signals (
    id              bigserial PRIMARY KEY,
    partition       text NOT NULL CHECK (partition ~ '^(0|[1-9][0-9]{0,18})$'),
    epoch           bigint NOT NULL CHECK (epoch >= 1),
    partition_seq   bigint NOT NULL CHECK (partition_seq >= 1),
    event_id        uuid NOT NULL,
    -- The project that owns the signal; 0 is the platform partition.
    project_id      bigint NOT NULL CHECK (project_id >= 0),
    signal_type     text NOT NULL CHECK (
                        length(signal_type) <= 128
                        AND signal_type ~ '^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$'),
    category        text NOT NULL,
    severity        text NOT NULL CHECK (severity IN ('info', 'low', 'medium', 'high', 'critical')),
    occurred_at     timestamptz NOT NULL,
    conversation_id uuid,
    -- The execution id (correlation.correlation_id).
    execution_id    text CHECK (execution_id IS NULL OR length(execution_id) BETWEEN 1 AND 128),
    canonical       bytea NOT NULL CHECK (octet_length(canonical) BETWEEN 2 AND 65536),
    prev_hash       bytea NOT NULL CHECK (octet_length(prev_hash) = 32),
    hash            bytea NOT NULL CHECK (octet_length(hash) = 32),
    recorded_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- Side column, outside the chained form.
    client_key      text CHECK (client_key IS NULL OR length(client_key) BETWEEN 1 AND 64),
    CONSTRAINT security_signals_event_id_key UNIQUE (event_id),
    CONSTRAINT security_signals_chain_key UNIQUE (partition, epoch, partition_seq),
    CONSTRAINT security_signals_partition_is_project CHECK (partition = project_id::text),
    CONSTRAINT security_signals_category_is_type_prefix CHECK (category = split_part(signal_type, '.', 1))
);

-- The console: a project's (or the platform's) signals newest first, and
-- the filters by type, severity, conversation and execution.
CREATE INDEX IF NOT EXISTS security_signals_project_time
    ON elitea_runtime.security_signals (project_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS security_signals_type_time
    ON elitea_runtime.security_signals (signal_type, occurred_at DESC);
CREATE INDEX IF NOT EXISTS security_signals_severity_time
    ON elitea_runtime.security_signals (severity, occurred_at DESC);
CREATE INDEX IF NOT EXISTS security_signals_conversation
    ON elitea_runtime.security_signals (conversation_id)
    WHERE conversation_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS security_signals_execution
    ON elitea_runtime.security_signals (execution_id)
    WHERE execution_id IS NOT NULL;

-- Append-only: only the clear client key may change.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_chained_columns_immutable()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.partition, NEW.epoch, NEW.partition_seq, NEW.event_id, NEW.project_id,
        NEW.signal_type, NEW.category, NEW.severity, NEW.occurred_at, NEW.conversation_id,
        NEW.execution_id, NEW.canonical, NEW.prev_hash, NEW.hash, NEW.recorded_at)
       IS DISTINCT FROM
       (OLD.id, OLD.partition, OLD.epoch, OLD.partition_seq, OLD.event_id, OLD.project_id,
        OLD.signal_type, OLD.category, OLD.severity, OLD.occurred_at, OLD.conversation_id,
        OLD.execution_id, OLD.canonical, OLD.prev_hash, OLD.hash, OLD.recorded_at) THEN
        RAISE EXCEPTION 'security signals are append-only'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS security_signals_append_only ON elitea_runtime.security_signals;
CREATE TRIGGER security_signals_append_only
    BEFORE UPDATE ON elitea_runtime.security_signals
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_chained_columns_immutable();

-- The one seam of the delete rule. Created only when absent: a later
-- migration replaces it (CREATE OR REPLACE) with the expired-epoch, legal
-- hold and project-deletion cases, and this file must never put the
-- refuse-all body back.
DO $$
BEGIN
    IF to_regprocedure('elitea_runtime.security_signal_row_deletable(text, bigint)') IS NULL THEN
        CREATE FUNCTION elitea_runtime.security_signal_row_deletable(p_partition text, p_epoch bigint)
        RETURNS boolean LANGUAGE sql STABLE AS $fn$ SELECT false $fn$;
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_delete_guard()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT coalesce(elitea_runtime.security_signal_row_deletable(OLD.partition, OLD.epoch), false) THEN
        RAISE EXCEPTION 'security signal partition % epoch % may not be deleted', OLD.partition, OLD.epoch
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN OLD;
END
$$;

DROP TRIGGER IF EXISTS security_signals_delete_guard ON elitea_runtime.security_signals;
CREATE TRIGGER security_signals_delete_guard
    BEFORE DELETE ON elitea_runtime.security_signals
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_delete_guard();

CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_no_truncate()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'security signals may not be truncated'
        USING ERRCODE = 'integrity_constraint_violation';
END
$$;

DROP TRIGGER IF EXISTS security_signals_no_truncate ON elitea_runtime.security_signals;
CREATE TRIGGER security_signals_no_truncate
    BEFORE TRUNCATE ON elitea_runtime.security_signals
    FOR EACH STATEMENT EXECUTE FUNCTION elitea_runtime.security_signals_no_truncate();

-- The head advances one row at a time, or rotates to an empty next epoch.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_heads_guard()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF NOT coalesce(elitea_runtime.security_signal_head_deletable(OLD.partition), false) THEN
            RAISE EXCEPTION 'security signal head % may not be deleted', OLD.partition
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        RETURN OLD;
    END IF;
    IF NEW.partition IS DISTINCT FROM OLD.partition THEN
        RAISE EXCEPTION 'security signal heads may only advance or rotate'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.epoch = OLD.epoch AND NEW.last_seq = OLD.last_seq + 1 THEN
        RETURN NEW;
    END IF;
    IF NEW.epoch = OLD.epoch + 1 AND NEW.last_seq = 0
       AND NEW.last_hash = decode(repeat('00', 32), 'hex') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'security signal heads may only advance or rotate'
        USING ERRCODE = 'integrity_constraint_violation';
END
$$;

DO $$
BEGIN
    IF to_regprocedure('elitea_runtime.security_signal_head_deletable(text)') IS NULL THEN
        CREATE FUNCTION elitea_runtime.security_signal_head_deletable(p_partition text)
        RETURNS boolean LANGUAGE sql STABLE AS $fn$ SELECT false $fn$;
    END IF;
END
$$;

DROP TRIGGER IF EXISTS security_signal_heads_guard ON elitea_runtime.security_signal_heads;
CREATE TRIGGER security_signal_heads_guard
    BEFORE UPDATE OR DELETE ON elitea_runtime.security_signal_heads
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signal_heads_guard();

DROP TRIGGER IF EXISTS security_signal_heads_no_truncate ON elitea_runtime.security_signal_heads;
CREATE TRIGGER security_signal_heads_no_truncate
    BEFORE TRUNCATE ON elitea_runtime.security_signal_heads
    FOR EACH STATEMENT EXECUTE FUNCTION elitea_runtime.security_signals_no_truncate();
