# Security signal settings: a deleted account is no longer named as their author (#3346, ADR-0058)

**What changed.**

- Shared migration 0363 lets `updated_by` of
  `elitea_runtime.security_signal_project_settings` (the project severity
  overrides of shared 0303) be NULL. A metadata-only change: no rewrite, no
  lock beyond the moment of the `ALTER`.
- Deleting a user account now clears the person as the author of each
  project severity override they wrote, and of each key of the platform
  **Security Signals** section (`centry.platform_config`, section
  `security_signals`) they saved, in the account delete's transaction. The
  settings stay in force and their changes stay in the security audit trail.
  The detection rule overrides already worked this way.

**Who is affected.** Nobody needs to act. Rows written before the upgrade by
people whose account was deleted earlier keep their author until the setting
is saved again; to clear them now, a database administrator can set
`updated_by` to NULL on rows whose author no longer has an account.

**What to do.** Nothing.
