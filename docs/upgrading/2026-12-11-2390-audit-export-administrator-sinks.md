# Audit export: the store of administrator sinks and its operator switch (#2390)

**What changes.**

- Shared migration 0380 adds the table
  `elitea_runtime.audit_export_sink_secrets` (one sealed secret for each
  sink and name). It also adds the columns `created_by` and `updated_by` to
  `elitea_runtime.audit_export_sinks`. The table is empty after the
  upgrade. No existing row changes.
- elitea-main can now hold administrator export sinks: sink records that a
  platform administrator (`security.export.manage`) creates at run time,
  with their secrets (`hmac_keys`, `static_headers`, `otlp_headers`,
  `pseudonym_key`) sealed under the vault master key. This release adds
  the store, the rules and the export of these sinks. The API route and
  the console form come in a later release, so no sink of this kind exists
  yet.
- An administrator sink sends only to a target that
  `main.auditExport.allowedTargets[]` admits, through the egress guard.
  With the default empty list, none can be created.
- The new value `main.auditExport.administratorSinks.enabled` (default
  `true`) renders `ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED`. `false` refuses
  every create and update (`administrator_sinks_disabled`) and stops the
  delivery to existing administrator sinks. Their records, positions and
  secrets are kept. An explicit `main.env` entry wins. The variable is in
  the start-up digest, so a change raises `platform.sink_changed` at the
  next start.
- The vault key rotation (`elitea-main vault rotate`) now also re-seals
  `audit_export_sink_secrets`.

**Who is affected.** Nobody needs to act. Operator sinks
(`main.auditExport.sinks[]` and the two environment sinks) do not change.

**What to do.** Nothing. Before you let administrators create sinks, make
sure of these items:

- the vault master key is set (`vault.keyring` or `SECRETS_MASTER_KEY`),
  because without it a write that sets a secret is refused;
- `main.auditExport.allowedTargets[]` lists the targets you approve.

To keep administrator sinks off, set
`main.auditExport.administratorSinks.enabled: false`.

**Rollback.** Migration 0380 is additive. An older release ignores the
new table and columns.
