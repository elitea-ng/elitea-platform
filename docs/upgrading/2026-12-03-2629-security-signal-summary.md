# Security signal window sweeper and summary signal (#2629, ADR-0058)

**What changes.**

- Every Main replica now runs a window sweeper for the security signal
  ledger, every 5 seconds. It closes each coalescing window whose end lies
  more than 10 seconds in the past and, for a window that folded signals,
  writes one summary signal (same type as the window's first row, with
  `count`, `first_seen`, `last_seen` and at most 20 `folded` event ids) in
  the same transaction. A window of one signal is closed with no summary.
  Replicas share the work; each window gets exactly one summary.
- A summary that fails is retried after a backoff (doubling, at most 5
  minutes); one that ingest refuses 5 times in a row closes its window with
  no summary (the window row keeps the count). A missing deployment key
  (`key_missing`) never closes a window: its summary is written once the key
  is back.
- At most once a minute per replica, the sweep also deletes rule counter and
  rule fire rows older than the longest rule window (7 days) from `elitea_runtime.security_signal_counters`
  and `elitea_runtime.security_signal_rule_fires`.
- New metric `elitea_security_signal_window_sweep_total` by `result`
  (`summarized`, `closed_empty`, `closed_no_summary`, `failed`).
- No migration: the window columns the sweeper writes (`closed_at`,
  `summary_signal_id`) and its index came with migration 0296. No
  configuration or Helm value: the interval and the grace are fixed until
  a later chart setting.
- The sweeper writes summaries with the same deployment key set as every
  other signal (ADR-0058 E0.14a); without the key there are no windows to
  sweep. It is stopped and joined at shutdown before the database pool
  closes, like the key reload timer.

**Who is affected.** Nobody on upgrade. Replicas whose clocks differ by more
than 10 seconds record a late signal as its own ledger row instead of folding
it: keep the replicas' clocks in sync (NTP).

**What to do.** Nothing.
