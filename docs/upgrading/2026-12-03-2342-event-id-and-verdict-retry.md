# LLM gateway: event id on verdicts and request log, verdict write retries (#2342, ADR-0058)

**What changes.**

- A new shared migration adds the column `event_id` (`uuid`, nullable, no
  default) to `gateway.guardrail_verdicts` and to `gateway.llm_request_logs`,
  and `request_event_id` to `gateway.guardrail_verdicts`. The change only
  updates the catalogue: it builds no index and adds no constraint, so it
  does not scan or lock either table for long.
- The gateway gives each request-log row and each verdict row its own id.
  Each verdict's `request_event_id` names the request-log row of the same
  request. Later security-signal stories use these ids to join a signal to
  its row.
- **A failed verdict write is no longer dropped.** When the database
  refused it for a reason that can pass, or the connection failed before or
  while it was sent, it is tried again twice (after 100 ms and after 400 ms).
  Rows that still fail stay in memory, at most 12,000 of them, and are
  written first with the next batch. While they are held, later batches make
  one attempt each and do not wait. Only when that queue is full are the
  oldest verdicts dropped. A row the database refuses for a reason that will
  not pass (bad data) is dropped alone, and the rows around it are written.
  The verdicts of a request-log batch the database refused are held too.
- `gateway_guardrail_verdict_write_failures_total` now counts only dropped
  verdicts: queue overflow, a row refused for good, and the rows still queued
  at a clean shutdown. It does not count every failed INSERT any more. It
  does not count the overflow while the verdict table does not exist yet
  (shared 0214 not applied), and nothing is counted when the gateway is
  killed without a shutdown. The gateway logs one line when dropping starts
  and one when the queue drains, with counts only. The 12,000-row limit is a
  setting in the gateway code and can be changed.
- **A verdict can now have two rows with the same `event_id`** (a reversible
  decision). When the connection fails after an INSERT was sent, the gateway
  writes the rows again, because the first write may or may not have been
  saved. The new counter `gateway_guardrail_verdict_unknown_outcome_retries_total`
  counts these retries. The run evidence, the chat notices and the agent
  scorecard now count one verdict per `event_id`.
- A new counter, `gateway_request_log_dropped_total`, is served on the
  gateway's `/metrics`. It counts the request-log records dropped because the
  request-log buffer was full.

**Who is affected.** Every deployment with the LLM gateway and a database.

**What to do.**

- Nothing is required. Rolling order does not matter: a gateway that starts
  before the migration writes its rows without the ids for five minutes at a
  time and keeps every row. A row without an id has a `NULL` `event_id`, as
  every row written before the upgrade does.
- If you alert on `gateway_guardrail_verdict_write_failures_total`, it now
  means lost verdicts, not failed attempts: a non-zero rate is a real loss.
  You can add an alert on `gateway_request_log_dropped_total` too.
- If your own queries read `gateway.guardrail_verdicts`, count distinct
  `event_id` (or the row `id` where `event_id` is `NULL`), not rows.
