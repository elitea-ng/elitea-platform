-- 0453_command_outbox_claim.sql — one publisher at a time works on a queued
-- command (ADR-0074 S4a, issue 4839).
--
--   elitea_runtime.command_outbox.claimed_until
--                             set by the agent publisher's selection to a few
--                             seconds ahead when it takes a row for a publish
--                             attempt, so a second Main replica that lists
--                             the same moment takes other rows. NULL, or a time
--                             in the past, means free. It is a hint for
--                             spreading work, never an authority: a row is
--                             still published at least once and marked at most
--                             once by the publication transaction, which locks
--                             the row and compares digests as before, and a
--                             claim that expires (a replica that died) is taken
--                             by the next listing.
--
-- LOCKS. One nullable column with no default: a catalogue-only change, the
-- table is not rewritten and no row is touched. ALTER TABLE takes ACCESS
-- EXCLUSIVE on command_outbox, so it waits behind every transaction that has
-- touched the table; lock_timeout bounds that wait at 10 seconds (the runner
-- repeats a run that lost it). Once it holds the lock the statement finishes in
-- milliseconds.

SET LOCAL lock_timeout = '10s';

ALTER TABLE elitea_runtime.command_outbox
    ADD COLUMN IF NOT EXISTS claimed_until timestamptz;
