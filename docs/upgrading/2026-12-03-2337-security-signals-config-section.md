# Security signals configuration section and severity overrides (#2337, ADR-0058)

**What changes.**

- The admin Configuration page has a new section, **Security Signals**
  (`security_signals`, in the Security area). Its keys are
  `severity_overrides`, `enabled_categories`, `coalescing_window_seconds`,
  `content_level_ceiling`, `default_identity_mode` and `address_truncation`.
  Each is validated on save.
- Only `severity_overrides` takes effect in this release. An entry
  `type=severity` changes every row of a type, and `type:disposition=severity`
  or `type:disposition:value=severity` changes one row. There are at most 256
  entries. A floor type (every `platform.*` type except `platform.sink_test`,
  and the three break-glass types) cannot go below its registry severity.
  The other keys are stored and read back; later releases apply them.
- Until the security signal permissions arrive (ADR-0058 E5.1), the section
  is guarded by `platform.config.view` and `platform.config.manage`. A holder
  of `platform.config.manage` can lower the severity of a type that is not a
  floor type. A save is refused under a break-glass elevation.
- Each save writes one `ai.elitea.security.v1.config.changed` security audit
  event (action `config.security_signals.changed`). The event names the
  changed keys and each severity override set, changed or removed (registry
  type names and severities), and no other value. It is written in the
  save's transaction; if it cannot be written, the save is rolled back.
- Ingest applies the overrides: `signal.severity` is the value after the
  overrides, and `signal.default_severity` stays the registry value. Each
  replica caches the overrides in memory, reads them at start-up, and reads
  them again in the background when the copy is older than 15 seconds. A
  save applies at once on the replica that saved it. A failed refresh keeps the last good overrides. A failed
  first read refuses signals with the new ingest reason `severity_overrides`.
- New metric
  `elitea_security_signal_severity_overrides_load_failures_total` by `held`.
- New shared migration 0303 creates
  `elitea_runtime.security_signal_project_settings`, the project override
  store (a project can only raise a severity). No tenant migration. Nothing
  writes the store yet; the project page comes later.

**Who is affected.** Administrators who hold `platform.config.manage` see the
new section. Nothing changes until someone saves an override.

**What to do.** Nothing. If you want only a security team to change
severities before the security permissions arrive, review who holds
`platform.config.manage`.
