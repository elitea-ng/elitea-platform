# Security signals: detection-weakening changes raise platform.control_disabled; categories and window in force (#2561, ADR-0058)

**What changes.**

- The Security Signals configuration keys `enabled_categories` and
  `coalescing_window_seconds` are now applied (they were stored but not in
  force). A signal of a category that is off is not recorded, unless it is a
  floor type; it is counted in `elitea_security_signals_rejected_total`
  with the reason `category_disabled`, which the
  `EliteaSecuritySignalsDropped` alert ignores. The window applies to every
  type that has no window of its own.
- These saves now raise `platform.control_disabled` (severity `high`), one
  per kind, in the transaction of the save:
  `category_disabled`, `coalescing_widened`, `severity_lowered` (a platform
  override, or a project override lowered or removed) and
  `retention_shortened` (the platform maximum of the `security_signal` or
  `gateway_request_log` retention class). The source `config.changed` event
  carries `control_disabled:<kind>` reasons.
- A platform retention change of those two classes now writes a
  `config.changed` security audit event (`config.retention.platform.changed`).
- A `config.security_signals.changed` event lists at most 20 override
  changes before `override_changes_more:<n>` (was 24), to leave room for
  the new reasons.
- No migration and no new setting.

**Who is affected.** Installs that saved `enabled_categories` or
`coalescing_window_seconds` with values other than the defaults: those
values now take effect on the first start after the upgrade. No signal is
raised for values saved before the upgrade.

**What to do.** Check the **Security Signals** section of the Configuration
page. If a category is off or the window is wider than you want, change it
before or right after the upgrade. A SIEM rule on `platform.control_disabled`
should accept change kinds it does not know.
