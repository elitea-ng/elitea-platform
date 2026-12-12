# Security signals: the posture route (#2678)

**What changes.**

- elitea-main serves `GET /api/v2/admin/security_signals/posture`. It needs
  the central permission `security.signals.view` in the administration
  mode, as the other security signal reads do. Shared migration 0327
  already grants it to `super_admin`, `admin` and `security_auditor`.
- The route lists the posture entries with a severity (`fail`, `warn` or
  `info`), a text key and labels. The list is never empty: the `info` entry
  `uninspected_modalities` is a stated limit and is always present. A list
  with no `fail` and no `warn` entry means that no source reports a
  weakness. A source that cannot be read gives no
  entry; the route still answers 200 and elitea-main logs the source once
  per change.
- The start-up log of the posture now logs each source that cannot be read
  and continues. Before, one failed read dropped every entry.
- No `client` operation changes; the generated clients change only in
  their contract header. There is no migration.

**Who is affected.** Administrators who read the security signal console.

**What to do.** Nothing. To clear the entry
`no_dedicated_security_recipient`, assign the Security auditor role to a
person.

**Rollback.** An older release does not serve the route; nothing is stored.
