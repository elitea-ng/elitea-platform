# Audit export sink registry: operator sinks and sink records (#2388)

**What changes.**

- Shared migration `0371_audit_export_sink_registry.sql` adds the
  definition columns `target`, `format` (default `elitea`), `framing`
  (default `envelope`), `max_batch_bytes`, `auth_mode` (default `hmac`;
  existing OTLP records become `headers`), `options` and `version` to
  `elitea_runtime.audit_export_sinks`, a trigger that bumps `version` on
  every change of a definition, and the one-row table
  `elitea_runtime.audit_export_operator_boot`. The closed type list of
  `0305` becomes a shape check: types and formats are validated by
  elitea-main. No position, counter or signal switch is touched; the export
  continues with no gap and no replay.
- The chart gains `main.auditExport.sinks[]` (empty by default). A non-empty
  list renders the ConfigMap `<release>-main-audit-export-sinks`, mounts it
  at `/etc/elitea/audit-export-sinks` and sets
  `ELITEA_AUDIT_EXPORT_SINKS_FILE`. The list holds no secret value: an entry
  names files of the Secret `main.auditExport.secretName`.
- elitea-main makes the operator sink records match the configuration at
  every start: entries are added or updated, and the record of an entry no
  longer listed is deleted with its positions (kept, disabled, while dead
  letters name it).
- The audit export PodMonitor and alert rules now also render when only
  `main.auditExport.sinks[]` is set.

**Who is affected.** Every deployment runs the migration on upgrade. With
only the `ELITEA_AUDIT_EXPORT_*` variables set, nothing else changes: the
sinks `otlp` and `webhook` keep their records and positions.

**What to do.** Nothing is required. To add sinks:

1. Put each sink's secret file (webhook signing keys, OTLP headers) in the
   Secret named by `main.auditExport.secretName`.
2. List the sinks:

   ```yaml
   main:
     auditExport:
       secretName: audit-export
       sinks:
         - name: siem_eu
           type: webhook
           url: https://siem.example.com/elitea
           keysFile: siem-eu-keys.json
   ```

3. `helm upgrade`. elitea-main refuses to start on an invalid entry and
   names it; fix the entry and upgrade again. A URL or endpoint with a
   query string or fragment is refused (put tokens in a secret file), and
   so is a name with `_` for a sink that is pseudonymous, stated or by the
   deployment default.

The names `otlp`, `webhook` and `decode` are reserved. A new sink starts at
the newest event and does not receive the history. Its security signal
switch is off until you set `signalsEnabled: true` on the entry;
`main.auditExport.signals.enabled` applies to the two environment sinks
only.

**Rolling upgrade.** Add `main.auditExport.sinks[]` in a separate upgrade,
after every pod runs this release. A pod of the previous release retires
the sink records it does not know on each export pass, so a sink added
while one still runs may lose its record and positions; this release
re-creates it at its next pass, and it then starts again at the newest
event. The two environment sinks are not affected.
