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
- **A failed verdict write is no longer dropped.** It is tried again twice
  (after 100 ms and after 400 ms). Rows that still fail stay in memory, at
  most 12,000 of them, and are written first with the next batch. Only when
  that queue is full are the oldest verdicts dropped.
  `gateway_guardrail_verdict_write_failures_total` now counts only these
  dropped rows, and the rows still queued at a clean shutdown. It no longer
  counts every failed INSERT. The gateway logs one line when dropping starts
  and one when it ends, with counts only. The 12,000-row limit is a setting
  in the gateway code and can be changed.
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
