---
date: 2026-12-07
---
## A security contact hears of every floor-type signal, and chart changes raise signals

Set `main.securitySignals.securityContact` to one e-mail address and it receives a short mail, with no content beyond the type, severity, time and ids, for every floor-type security signal, independent of notification routes. elitea-main also compares the signal and export configuration with the last start: a changed chart value raises `platform.control_disabled` or `platform.sink_changed` naming the changed variables, once, however many replicas start. `main.securitySignals.enabled: false` is not honoured yet: signals are still recorded. See [Changes between two starts and the security contact](/console/enterprise-controls/audit-evidence-and-retention#changes-between-two-starts-and-the-security-contact).
