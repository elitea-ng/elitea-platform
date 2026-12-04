# Security signals: platform.signal_dropped for lost gateway signals (#2651, ADR-0058)

**What changes.**

- New shared migration `0306_gateway_signal_publish_failures.sql`: the
  table `gateway.security_signal_publish_failures`, one row per gateway
  replica and signal type. It creates nothing else.
- Each gateway replica writes its cumulative count of security signals it
  never published (failed publishes and dropped signals, any reason) to
  that table every 15 seconds when a count changed, and at least hourly.
  A database error never delays a model call; the next write retries.
- Every 30 seconds one elitea-main replica (advisory lock) reads the table
  and raises one `platform.signal_dropped` per row whose count grew, for
  `content.provider_refusal`, `access.authn_failed` and
  `egress.host_refused`, the gateway signals no row can rebuild. The
  signal is labelled with the lost type and counts the signals lost since
  the last read. It never names the gateway replica. Rows not written for
  a day are deleted.

**Who is affected.** Installs with NATS. During a long outage of the
signal stream, expect about two `platform.signal_dropped` a minute per
type and gateway replica, each with its own count (they are never folded
into a window).

**What to do.** Run the migrations (`elitea-migrate`) before rolling out
the gateway; a gateway that cannot write the table logs one line a minute
and serves as usual. See the operations runbook, *Security signals do not
arrive*.
