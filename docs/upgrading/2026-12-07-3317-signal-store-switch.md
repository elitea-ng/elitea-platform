# Security signals: the store switch is applied (#3317, ADR-0058)

**What changes.**

- `main.securitySignals.enabled: false` (`ELITEA_SECURITY_SIGNALS_ENABLED`)
  is now applied. Until this release it was read and validated but every
  signal was still recorded.
- With the switch off, elitea-main records only floor types: every
  `platform.*` type except `platform.sink_test`, and the three
  `access.break_glass_*` types. They are still mailed to
  `main.securitySignals.securityContact`.
- Every other signal is refused before it is written and counted in
  `elitea_security_signals_dropped_total` with the new reason
  `rejected_store_disabled`. The chart's `EliteaSecuritySignalsDropped` alert
  ignores that reason, as it ignores `rejected_category_disabled`.
- Rules and their derived signals, notifications, the console's signal
  counts and sink export see nothing of the refused types, so their counts
  read zero for the whole time the switch is off. Nothing of that period can
  be read back after the switch is turned on again.
- The security audit event chain and the agent circuit breaker are not
  affected.
- An install that already has `enabled: false` raises `platform.control_disabled`
  (`store_disabled`) once at the first start of this release, though no value
  changed, and a fresh install that starts with it off does too.
- While the switch is off, the reconcile routine skips its rounds and
  coalescing windows with repeats stay open until the switch is on again. A
  reported batch keeps its floor-type signals.
- The start-up warning now says the store is off, and the signal posture has
  a new entry (source `store`, reason `store_disabled`). The console does not
  show the switch yet; the posture card comes with a later release.

**Who is affected.** Only installs that set `main.securitySignals.enabled:
false`. The default, `true`, records every signal as before. No migration.

**What to do.** If you set `enabled: false` and expected signals to keep
being recorded, set it to `true` before you upgrade. To stop only the export
of signals to sinks, use `main.securitySignals.exportEnabled: false` instead.
