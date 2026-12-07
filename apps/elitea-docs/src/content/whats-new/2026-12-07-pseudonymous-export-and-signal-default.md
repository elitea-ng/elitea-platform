---
date: 2026-12-07
---
## Security signals are exported by default, with identity mode rules

`main.securitySignals.exportEnabled` now defaults to `true`, so a fresh install sends security signals to its OTLP and webhook sinks without further settings. An upgraded install still keeps them off per sink until you set `main.auditExport.signals.enabled: true`. The rules for a sink's identity mode are in place for the sink administration release: under a `pseudonymous` deployment default, new sinks will start pseudonymous and switching one to identified will need the re-identify permission and a stated reason. Every mode change and key rotation is audited, and a change to identified raises `platform.sink_changed`. See [Pseudonymous identity mode](/reference/audit-event-schema#pseudonymous-identity-mode).
