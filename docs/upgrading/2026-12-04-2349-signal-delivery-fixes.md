# Security signal delivery: fewer lost signals under contention and a slow database (#2349, #2345, ADR-0058)

**What changes.**

- The drain of the gateway's signal stream in elitea-main no longer
  terminates a message when its store hits a unique-key conflict (SQLSTATE
  23505) with a concurrent writer. It redelivers it, and a redelivery stores
  it or finds it stored. Other data refusals (class 22 and the other class 23
  codes) are still terminated and counted as `storage_refused`.
- A per-signal store failure that is not ingest's refusal of the signal is
  now redelivered (`nak`, reason `transient`), not terminated.
- The LLM gateway's signal publisher waits at most 150 ms (was 2 s) for the
  optional agent lookup that fills a signal's application id. With a slow or
  unavailable database the signal is published without it, and elitea-main
  still attributes it by execution id. A database slowdown no longer
  throttles publishing until the buffer drops signals.

**Who is affected.** Deployments with more than one elitea-main replica, and
deployments whose database is slow during bursts of gateway refusals. No
migration, no Helm key, no contract change.

**What to do.** Nothing.
