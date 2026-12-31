# Worker: an event write no longer reads the whole session (#4896)

**What changed.** Agentstate migration `0022_session_capacity_counters.sql` adds a nullable `payload_digest` to `agent_session_events` and three counters to `agent_session_writers` (`event_count`, `stored_bytes`, `counted_through_ordinal`). A worker that knows them compares a repeated event by its digest and checks the size limits of a session from the counters, instead of reading the stored payload and counting every event of the session. The limits and the decisions are the same as before.

**Who is affected.** Every installation; the migration runs when the main service starts. It takes a short table lock on the two tables. Its `lock_timeout` is 10 seconds: a long transaction on one of them makes the migration fail without a change, and it runs again at the next start. The columns have no default on the event table, so nothing is rewritten.

**What to do.** Nothing. Update the main service first (it applies the migration), then the workers. A worker of an earlier release keeps working with the new columns present; the counters then stand behind the events it wrote, and the first write of a newer worker counts the session again and corrects them. A new worker that starts before the migration ran reads the sessions as before and logs a warning.
