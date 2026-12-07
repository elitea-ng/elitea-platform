-- 0323_security_signal_trace_id.sql — the trace id column of the security
-- signal ledger (ADR-0058 section 11, story E8.24, issue 2696).
--
-- elitea_runtime.security_signals.trace_id is the W3C trace id (32 lower-case
-- hexadecimal digits) of the request that raised the signal, so a signal can
-- be joined to that request's trace and to the gateway request log. It is a
-- queryable COPY of correlation.trace_id of the chained form: ingest fills
-- both from the producer's trace id, or from the valid span of the request
-- when the producer named none (internal/securitysignal, ingest). A signal
-- raised with no valid span stores NULL; no id is ever made up.
--
-- NOT CHAINED. The chained form already carries the id, so the hash covers
-- it there; this column is a storage column outside the chained form, like
-- client_key. The append-only trigger of 0294
-- (security_signals_chained_columns_immutable) lists the chained columns
-- one by one and is not changed: it does not cover this column, and the
-- chain verifier does not read it. Changing it never breaks verification.
--
-- Nullable, NO default: existing rows are not backfilled (NULL), and adding
-- a nullable column with no default rewrites no row. Its CHECK is added
-- NOT VALID, so the migration does not scan the ledger either: the ALTERs
-- take a brief ACCESS EXCLUSIVE lock and touch no row.
--
-- No index: the ledger is not partitioned (0294), so a lookup index would be
-- one build over the whole table under this transaction; the console lookup
-- by trace id is a later story's (ADR-0058 E5) and adds its index then.
--
-- A corpus without the ledger (0294) skips the column. Idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps the file. No permission, no table,
-- no trigger change.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RAISE NOTICE '0323: security_signals absent, no trace id column to add';
        RETURN;
    END IF;

    ALTER TABLE elitea_runtime.security_signals
        ADD COLUMN IF NOT EXISTS trace_id text;

    -- NOT VALID: a CHECK added with the column would make PostgreSQL scan
    -- the whole ledger to validate it, under the ACCESS EXCLUSIVE lock of
    -- this ALTER, stalling every signal append for the scan. Every
    -- existing row holds NULL, which the CHECK admits, so there is nothing
    -- to validate; the CHECK is enforced on every insert and update from
    -- here on.
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
         WHERE conrelid = 'elitea_runtime.security_signals'::regclass
           AND conname = 'security_signals_trace_id_form'
    ) THEN
        ALTER TABLE elitea_runtime.security_signals
            ADD CONSTRAINT security_signals_trace_id_form
            CHECK (trace_id IS NULL OR (trace_id ~ '^[0-9a-f]{32}$' AND trace_id <> repeat('0', 32))) NOT VALID;
    END IF;

    COMMENT ON COLUMN elitea_runtime.security_signals.trace_id IS
        'W3C trace id of the request that raised the signal: a queryable copy of correlation.trace_id of the chained form, outside the chain (shared 0323, ADR-0058 E8.24). NULL when the signal was raised with no valid span.';
END
$$;
