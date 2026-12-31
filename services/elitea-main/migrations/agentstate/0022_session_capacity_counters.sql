-- The event write of a session reads two things that grew with the session:
-- the stored payload of an event with the same id (compared whole, up to 2 MiB),
-- and the count and bytes of every stored event (a scan of the session).
-- ADR-0074 S2b replaces both with values kept next to the write.
--
-- - agent_session_events.payload_digest: the SHA-256 of event_payload, set by
--   a writer that knows this column. An event without one (written before
--   this file, or by an older worker) is still compared by its payload.
-- - agent_session_writers.event_count and stored_bytes: the count and the
--   payload bytes of the stored events of the session, kept by every write of
--   a worker that knows these columns. counted_through_ordinal is the
--   next_event_ordinal the two numbers are exact for: a worker that predates
--   this file allocates ordinals without keeping the numbers, so they stand
--   behind next_event_ordinal until a newer worker has counted the session
--   again (it computes the totals once, under the writer row lock, and
--   catches up). The newer worker uses the numbers only while the two ordinals
--   are equal; otherwise it counts, as before this file.
-- A fresh row is exact: no event, next_event_ordinal 1, counted through 1.
--
-- The ledgered runner wraps the file in one transaction, so each ALTER keeps
-- its table lock until the end. lock_timeout bounds the wait for that lock (not
-- the work): a long writer transaction then fails the migration, which runs
-- again at the next start. The new columns of the event table have no default,
-- so there is no rewrite of the big table; the writer table is small and its
-- defaults are constants (no rewrite either). The CHECKs are added NOT VALID:
-- existing rows hold NULL or a constant that each CHECK accepts, so validating
-- would only scan the table once more; they bind every new row. Idempotent.
-- No BEGIN/COMMIT.
SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE elitea_runtime.agent_session_events
    ADD COLUMN IF NOT EXISTS payload_digest BYTEA;

ALTER TABLE elitea_runtime.agent_session_writers
    ADD COLUMN IF NOT EXISTS event_count BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS stored_bytes BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS counted_through_ordinal BIGINT NOT NULL DEFAULT 1;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint con
        JOIN pg_class cls ON cls.oid = con.conrelid
        JOIN pg_namespace ns ON ns.oid = cls.relnamespace
        WHERE ns.nspname = 'elitea_runtime'
          AND cls.relname = 'agent_session_events'
          AND con.conname = 'agent_session_events_payload_digest'
    ) THEN
        ALTER TABLE elitea_runtime.agent_session_events
            ADD CONSTRAINT agent_session_events_payload_digest CHECK (
                payload_digest IS NULL OR octet_length(payload_digest) = 32
            ) NOT VALID;
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint con
        JOIN pg_class cls ON cls.oid = con.conrelid
        JOIN pg_namespace ns ON ns.oid = cls.relnamespace
        WHERE ns.nspname = 'elitea_runtime'
          AND cls.relname = 'agent_session_writers'
          AND con.conname = 'agent_session_writers_capacity_counters'
    ) THEN
        ALTER TABLE elitea_runtime.agent_session_writers
            ADD CONSTRAINT agent_session_writers_capacity_counters CHECK (
                event_count >= 0
                AND stored_bytes >= 0
                AND counted_through_ordinal >= 1
            ) NOT VALID;
    END IF;
END
$$;
