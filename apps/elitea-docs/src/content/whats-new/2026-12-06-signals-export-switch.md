---
date: 2026-12-06
---
## Each SIEM sink has its own security signal switch

With the signal export on (`main.securitySignals.exportEnabled`), each audit export sink now has its own switch for security signals. A fresh install sends them to its OTLP and webhook sinks right away. An upgraded install keeps them off until you set `main.auditExport.signals.enabled: true`, so an existing SIEM never gets a new event type without notice. While signals are off for a sink, elitea-main logs a notice at start-up that names the sink and the setting that turns them on. See [Security signals on the audit export](/deployment/operations#security-signals-on-the-audit-export).
