# Access: security signal permissions and the Security auditor's signal reads (#2403, ADR-0058)

**What changed.** Shared migration `0327_security_signal_permissions.sql` adds
six permissions and grants them as explicit rows:

- `super_admin` and `admin` (administration mode): `security.signals.view`,
  `security.signals.project.view`, `security.signals.review`,
  `security.signals.manage`, `security.export.manage`.
- The default-mode `admin` role, and the `admin` role of every project whose
  permissions were saved: `security.signals.project.view`.
- The built-in `security_auditor`: `security.signals.view`,
  `security.signals.project.view`, `runs.evidence.read`.
- Nobody: `security.signals.reidentify`.

No grant is removed and no role is assigned. A custom administration role named
`security_auditor` that is not recorded as built-in (no row in
`elitea_auth.admin_role_seeds`) is left unchanged; the migration log names it.

**Who is affected.** Every deployment. Nothing uses the permissions yet: the
security signal routes arrive in later releases. The entitlement export reports
the new grants under five new capability labels (`read_security_signals`,
`triage_security_signals`, `manage_security_signals`, `manage_security_export`,
`reidentify_security_signals`); an identity governance tool that maps labels may
need the new ones.

**What to do.** Nothing to keep working. If people should be able to resolve
pseudonyms, a global administrator creates a custom administration role with
`security.signals.reidentify` and assigns it to them. If the migration log names
a custom `security_auditor`, rename it (the access posture reports it as
`builtin_name_collision`).
