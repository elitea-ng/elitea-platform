# The dedup ledger of spend deltas is pruned, and its index is built on upgrade (ADR-0078, #4872)

**What changed.** `gateway.processed_event_ids` holds one row for every billed request, so that a spend delta that is delivered again adds nothing. Nothing deleted a row, so the table grew without bound. The new elitea-scheduler routine `scheduler.processed_events_retention` deletes rows older than the larger of 14 days and twice the `MaxAge` of the delta stream (`natsBootstrap.deltas.maxAge`, 72 hours by default), in small batches, outside maintenance windows. It deletes nothing while the stream has no age limit. A new setting, `scheduler.env.ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE`, takes the stream's age when the scheduler may not read it from NATS; the chart fills it from `natsBootstrap.deltas.maxAge`. When the scheduler can read neither the stream nor the setting, it deletes nothing and raises the alert; no age is assumed.

**An index is built.** Shared migration 0456 creates `processed_event_ids_processed_at_idx` on `gateway.processed_event_ids (processed_at)`. While it is built, new rows cannot be added to that one table; the budget write-back and the gateway's outage path wait. Nothing is lost and nothing is counted twice: a delta that waits stays in the NATS stream and is applied when the build ends. The build reads the table once, so the time grows with the number of rows: expect roughly 10 to 40 seconds for each 10 million rows on ordinary disks (an estimate; the real time depends on the disk). The migration gives up after 5 seconds of waiting for the lock and can be run again.

**Who is affected.** Operators who run the scheduler with the budget write-back. The table is large after months of traffic (it holds a row for every billed request since the platform started). If it holds more than about 50 million rows, build the index first, while the platform runs, so that the migration only finds it:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS processed_event_ids_processed_at_idx
    ON gateway.processed_event_ids (processed_at);
```

If that statement is interrupted it leaves an invalid index. The migration drops an invalid index and builds it again; the sweeper uses only a valid index.

**Raising the stream age.** The window is twice the stream age, and rows younger than the old window are already gone. Before you raise `natsBootstrap.deltas.maxAge` by a lot (for example from 72 hours to 30 days), wait until the window has grown: raise it in steps, and keep the new age for at least the new window (twice the new age) before you rely on it for a long outage. Until then a delta that waits longer than the old window could arrive after its row was removed.

**What to do.** Nothing on a normal installation. After the upgrade the first passes delete the old rows, at most 1,000,000 rows in one pass of ten minutes; a table of hundreds of millions of rows needs several hours to days to shrink. If you run the scheduler outside the chart and raised the stream's age, set `ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE` to the same value. The alert `EliteaProcessedEventsSweepRefused` tells you when the routine cannot prove its window safe.
