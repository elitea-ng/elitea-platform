-- 0301_audit_events_trace_identity.sql — every centry.audit_events row gets a
-- trace identity (ADR-0058 E10.1, issue 2473).
--
--   centry.audit_events_trace_identity()
--                     fills trace_id (32 hex digits) and span_id (16 hex
--                     digits) of a row inserted with no trace id. A row
--                     that carries a trace id keeps it, and its span id.
--   audit_events_trace_identity (BEFORE INSERT, FOR EACH ROW)
--                     runs the function. BEFORE, so the row it changes is
--                     the row stored; PostgreSQL fires every BEFORE row
--                     trigger before any AFTER row trigger, so the hash
--                     chain (zz_audit_events_chain, AFTER INSERT, shared
--                     0206/0276) hashes the filled ids like any other value.
--
-- WHY A TRIGGER. The Go recorder (internal/audit) fills the ids itself, from
-- the caller's OpenTelemetry span or made up. But five writers insert with
-- raw SQL and never pass through it: the browser session relay, the cloud
-- executor attestation, the entitlement export, the evidence content read and
-- the access review export; and so do the E2E seeder and any future writer.
-- Without a trace id a row is grouped by nothing, and the Audit Trail's
-- default Traces view did not show it. This is the backstop; Go ids win.
--
-- The made-up ids are random (gen_random_uuid, core since PostgreSQL 13): a
-- row with no request is one trace of one span.
--
-- Rows stored before this file keep trace_id NULL. They are not backfilled:
-- trace_id is in the canonical form the chain hashes, and
-- audit_events_append_only refuses that UPDATE on a chained row. The trace
-- reads show such a row as a one-span trace keyed 'row-<id>' instead.
--
-- No data, no permission. Idempotent; tolerates a database without
-- centry.audit_events. No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0301: centry.audit_events absent, no trace identity trigger';
    RETURN;
END IF;

CREATE OR REPLACE FUNCTION centry.audit_events_trace_identity()
RETURNS trigger
LANGUAGE plpgsql
AS $fn$
BEGIN
    IF NEW.trace_id IS NULL OR NEW.trace_id = '' THEN
        NEW.trace_id := replace(gen_random_uuid()::text, '-', '');
        NEW.span_id := left(replace(gen_random_uuid()::text, '-', ''), 16);
    END IF;
    RETURN NEW;
END
$fn$;

DROP TRIGGER IF EXISTS audit_events_trace_identity ON centry.audit_events;
CREATE TRIGGER audit_events_trace_identity
    BEFORE INSERT ON centry.audit_events
    FOR EACH ROW EXECUTE FUNCTION centry.audit_events_trace_identity();
END
$$;
