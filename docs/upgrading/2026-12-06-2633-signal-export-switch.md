# Audit export: per-sink security signal switch, off after an upgrade (#2633, ADR-0058)

**What changes.**

- Shared migration 0313 adds the nullable column `signals_enabled` to
  `elitea_runtime.audit_export_sinks`: each sink's own security signal
  switch. Existing rows read `NULL` (unset). No row is rewritten.
- Whether a sink receives security signals is now decided in two layers:
  1. the export gate `main.securitySignals.exportEnabled`
     (`ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED`, default `false`). While it is
     `false`, no signal leaves on any sink, as before;
  2. with the gate on, each environment sink's switch: the new
     `main.auditExport.signals.enabled` (`ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED`)
     when it is set, else the record's `signals_enabled`, else the install:
     **on for a fresh install, off for an install that was upgraded**.
- A sink whose switch is off gets no signal and has no signal stream
  position. Any position it had is dropped, so it neither holds retention
  back nor counts as losing signals. elitea-main logs
  `auditexport: security signals are off for this sink` when it first sees
  a sink off after a start, and again when a sink turns from on to off,
  with the reason and the setting that turns it on.
- `main.securitySignals.exportEnabled` now exists in the chart (the #2335
  note said to use `main.env` until it did). A
  `main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED` you already set still
  wins, also over `exportEnabled: false`. Setting `exportEnabled: true`
  beside a `main.env` value that is not `true` is refused at render.
- `main.auditExport.signals.enabled` is unset by default and then renders no
  variable at all. Unset is not `false`. A `main.env` entry of that name is
  refused.

**Who is affected.** Installs that turned the export gate on. On an upgraded
install, the OTLP and webhook sinks stop receiving signals until you turn
them on. That way a SIEM licence or parser never gets a new event type
without notice. A fresh install is unaffected.

**What to do.**

- To send signals to the environment sinks of an upgraded install, set
  `main.securitySignals.exportEnabled: true` and
  `main.auditExport.signals.enabled: true`.
- To keep them off on a fresh install, set `main.auditExport.signals.enabled: false`.
- Move a `main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED` to
  `main.securitySignals.exportEnabled`. Until you do, the `main.env` entry
  decides, and setting `exportEnabled: false` does not turn the export off.
- `ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED` takes exactly `true` or `false`
  (any case); another value stops elitea-main from starting.
- The full order of precedence is in "Security signals on the audit export" in
  `apps/elitea-docs/src/content/docs/deployment/operations.mdx`.
