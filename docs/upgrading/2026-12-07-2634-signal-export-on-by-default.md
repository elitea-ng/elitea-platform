# Security signals: the export gate is on by default; identity mode rules (#2634, ADR-0058 E0.9b)

**What changes.**

- `main.securitySignals.exportEnabled` (`ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED`)
  now defaults to `true`, in the chart and in elitea-main.
- With the gate on, each sink's own switch still decides. For the two
  environment sinks that is `main.auditExport.signals.enabled`, else the sink
  record: **on for a fresh install, off for an upgraded install**. An upgraded
  install therefore sends no signal to its SIEM until you set
  `main.auditExport.signals.enabled: true`.
- The chart no longer refuses `exportEnabled: true` beside a
  `main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED` entry. Such an entry, from
  the #2335 upgrade note, still wins and is rendered once.
- The rules for the console key `security_signals.default_identity_mode`
  are built in but not in force yet: nothing creates a sink or changes its
  mode before the sink administration release (#2390). From then on, a new
  operator or administrator sink starts `pseudonymous` when the key is
  `pseudonymous`, and a change to `identified` needs the permission
  `security.signals.reidentify` and a stated reason. The two environment
  sinks stay `identified`.

**Who is affected.** Every install that left `exportEnabled` unset (it was
`false`). A fresh install now exports signals by default. An upgraded install
exports them only once `main.auditExport.signals.enabled` is `true`.

**What to do.** To keep the export off everywhere, set
`main.securitySignals.exportEnabled: false`. To send signals to an existing
SIEM after the upgrade, set `main.auditExport.signals.enabled: true`. If you
set `main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED` earlier, remove it and
use `main.securitySignals.exportEnabled`.
