---
date: 2026-12-07
---
## Security signals are exported by default, with identity mode rules

`main.securitySignals.exportEnabled` now defaults to `true`, so a fresh install sends security signals to its OTLP and webhook sinks without further settings. An upgraded install still keeps them off per sink until you set `main.auditExport.signals.enabled: true`. New operator and administrator sinks start pseudonymous when the deployment default identity mode is `pseudonymous`; under that default, switching a sink to identified needs the re-identify permission and a stated reason. Every mode change and every pseudonym key rotation is audited, and a mode change raises `platform.sink_changed`. See [Pseudonymous identity mode](/reference/audit-event-schema#pseudonymous-identity-mode).
