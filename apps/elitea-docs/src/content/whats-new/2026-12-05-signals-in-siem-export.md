---
date: 2026-12-05
---
## Security signals can go to your SIEM

The audit export can now send the security signal ledger as its own stream, `security_signal`, to the same OTLP and webhook sinks as the audit trail. It is off by default: set `ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED=true` to turn it on. Each project's signals arrive in chain order with their chain fields, so your SIEM can check the chain. A busy project cannot hold back the platform's signals. OTLP records take their severity from the signal (a `critical` signal is `FATAL`). A person is sent as a user id, or as `unknown` once erased. An access signal's client address goes to the OCSF form, shortened to its /24 or /48 unless you set `address_truncation` to `full`. See [Signals on the export](/reference/audit-event-schema#signals-on-the-export).
