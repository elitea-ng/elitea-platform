# Security signal metrics on elitea-main's metrics port (#2338, ADR-0058)

**What changes.**

- elitea-main's metrics port (`ELITEA_AUDIT_EXPORT_METRICS_ADDR`, default
  `:9464`) serves four more metrics, also with the audit export off:
  `elitea_security_signals_total{category,type,severity,confidence,disposition,component}`,
  `elitea_security_signals_dropped_total{reason}`,
  `elitea_security_signal_ingest_lag_seconds{source}` and
  `elitea_security_signals_reconciled_total` (at `0` until the reconcile
  routine ships). Every label value is from a closed list; no series has a
  user, project or agent label.
- About 500 zero series per replica exist from the first scrape (one per
  registered signal type, disposition and default severity, for each
  confidence and the components `main` and `gateway`), so `increase()`
  sees a first event.

**Who is affected.** Installs that scrape elitea-main's metrics port: the
scrape grows by about 500 series per replica.

**What to do.** Nothing is required: no environment variable, Helm key or
schema changes. The alert rules on these metrics come in a later release
(E0.11b, #2637). See *Security-signal metrics* in the operations guide.
