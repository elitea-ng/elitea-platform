-- 0456_processed_event_ids_processed_at_index.sql — the index the dedup
-- ledger's retention sweep needs (ADR-0078, issue 4872).
--
-- gateway.processed_event_ids holds one row for every billed delta the budget
-- write-back or the gateway's outage path applied; it lets a redelivered delta
-- add nothing. Nothing deleted a row. elitea-scheduler's routine
-- scheduler.processed_events_retention now deletes the rows older than the
-- larger of 14 days and twice the MaxAge of the delta stream, in batches of
-- 5,000 ordered by processed_at. Without an index on processed_at each batch
-- would read the whole table, so the routine starts its work only when this
-- index exists and is valid.
--
-- THE LOCK. CREATE INDEX takes SHARE on the table until it is built: a claim
-- (an INSERT) waits meanwhile. A waiting claim only delays the drain of the
-- delta stream; the delta stays in the stream and is applied when the lock
-- ends, so no spend is lost or counted twice. The build reads the table once;
-- the upgrade note (docs/upgrading/2026-12-30-4872-dedup-ledger-retention.md)
-- gives the time to expect per million rows and the way to build the index
-- first with CREATE INDEX CONCURRENTLY on a very large table, which this file
-- then finds and leaves as it is (IF NOT EXISTS), unless an interrupted build left
-- it INVALID: it is then dropped and built again. The ledgered runner wraps
-- every file in one transaction, so a CONCURRENTLY build cannot be done here.
-- lock_timeout makes the migration fail instead of queueing behind a long
-- transaction (which would block every later claim as well); run it again.
--
-- No grant: the scheduler role already has DELETE on the table through the app
-- role's table grants (shared 0374 and 0389); the gateway role keeps SELECT and
-- INSERT only (shared 0377). Additive and idempotent.

SELECT set_config('lock_timeout', '5s', true);

DO $migration$
BEGIN
    -- An interrupted CREATE INDEX CONCURRENTLY leaves an INVALID index that
    -- IF NOT EXISTS would accept. It is dropped and built again.
    IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('gateway.processed_event_ids_processed_at_idx') AND NOT indisvalid) THEN
        DROP INDEX gateway.processed_event_ids_processed_at_idx;
    END IF;
END
$migration$;

CREATE INDEX IF NOT EXISTS processed_event_ids_processed_at_idx
    ON gateway.processed_event_ids (processed_at);
