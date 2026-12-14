# Security signals: platform.signal_dropped for egress proxy signals that never reached Main (#3648, ADR-0058)

**What changes.**

- New shared migration `0388_egress_proxy_undelivered_signals.sql`: the
  table `elitea_runtime.egress_proxy_undelivered_signals`, one row per
  egress proxy process and signal type. It creates nothing else.
- New method `EgressAuditService.ReportUndeliveredSignals` on elitea-main's
  control listener, for the same client identity as the run summaries
  (`ELITEA_EGRESS_AUDIT_CLIENTS`). Nothing new is configured.
- Every 15 seconds the egress proxy reports its count, per signal type, of
  the refusal signals it could not deliver: a full queue, a delivery that
  failed every attempt, or a queue that shutdown could not drain. The
  report has its own timer, so a full signal queue never holds it back.
- elitea-main raises one `platform.signal_dropped` per type for each
  increase, labelled with the lost type and `producer:elitea-egress-proxy`,
  with the number lost as its count. It never names the proxy replica.
  Each increase is raised once, whichever Main replica receives the report
  and across restarts. Rows not reported for a day are deleted.
- elitea-main's own request-path drops (`buffer_full_authed`,
  `buffer_full_preauth`, `ingest_error`) still raise no
  `platform.signal_dropped`: they stay on
  `elitea_security_signals_dropped_total` and the alert
  `EliteaSecuritySignalsDropped`.

**Who is affected.** Installs with the egress proxy and its audit
reporting turned on (`ELITEA_EGRESS_PROXY_AUDIT_TARGET`). While Main
cannot take the proxy's signals, expect one `platform.signal_dropped` per
lost type and proxy process every 15 seconds that the count grows.

**What to do.** Run the migrations (`elitea-migrate`), then roll out
elitea-main before the egress proxy. A proxy that reaches an older Main
logs `egress_proxy.undelivered_report_failed` (at most once a minute) and
keeps the count on `egress_proxy_signals_dropped` only. Route
`EliteaSecuritySignalsDropped` to your security team as well as to
on-call.
