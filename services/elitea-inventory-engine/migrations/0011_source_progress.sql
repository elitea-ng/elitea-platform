-- Live ingestion progress on the source status row (#3924).
--
-- The progress lines a run streams are custom_events, which the host
-- deletes as it hands them out: the first poll takes them, and a second
-- viewer or a reloaded tab sees nothing. The row said "Starting
-- ingestion..." for the whole run. These two columns make the row the
-- place where every viewer reads how far a run is.
--
--   progress      the run's progress object, written at most every three
--                 seconds while the source is in_progress: the phase, the
--                 files done, failed and in all, the files being read now,
--                 the model calls and tokens, and an estimate of the time
--                 left in the phase. NULL when no run is going. The keys are
--                 documented in the Inventory docs (live progress); a reader
--                 ignores a key it does not know.
--   heartbeat_at  when the running engine last wrote the row. An
--                 in_progress row whose heartbeat stops moving belongs to a
--                 run that is gone.
--
-- With these, get_ingestion_status also names the running run's invocation,
-- so a viewer that did not start it can stop it. The engine finds it in the
-- host's invocations table (0009); 0009 says the engine does not read that
-- table, and that is no longer so: it reads it, and never writes it.
--
-- 0001 to 0010 are applied and checksummed; they are not edited.

ALTER TABLE inventory_graph.sources
    ADD COLUMN IF NOT EXISTS progress     jsonb,
    ADD COLUMN IF NOT EXISTS heartbeat_at timestamptz;
