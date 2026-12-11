# Audit export: operator allowlist of sink targets (#2389, ADR-0058 E4.2)

**What changed.**

- New chart value `main.auditExport.allowedTargets[]`. It lists the targets
  that an administrator or project export sink may send to. The chart renders
  it to the file named by `ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE`. The
  target is checked when the sink is saved and before every send.
- Operator sinks are not subject to the list: the two environment sinks and
  `main.auditExport.sinks[]`.
- An entry names a tenant host. A Logs Ingestion host
  (`*.ingest.monitor.azure.com`) also pins `dataCollectionRuleId` and
  `entraTenantId`. Any other host on a multi-tenant vendor domain (below)
  must pin `credentialFingerprints`, computed with
  `elitea-main audit-export fingerprint` (an HMAC under the deployment HMAC
  key); the chart and the start refuse it without them.
- A wildcard on a multi-tenant vendor domain is refused at chart render and
  at start. The domains are `splunkcloud.com`, `datadoghq.com`,
  `datadoghq.eu`, `ingest.monitor.azure.com`, `elastic-cloud.com`,
  `chronicle.security` and `googleapis.com`.
- A changed allowlist file raises `platform.sink_changed` at the next start
  (the boot digest).

**Who is affected.** Nobody needs to act on upgrade. The list is empty by
default, which admits only operator sinks: this is all a deployment had
before. Administrator and project sinks arrive in a later release (E4.3a);
fill the list before you create them.

**What to do.** Nothing now. Before you let administrators create sinks, list
your SIEM tenants' hosts under `main.auditExport.allowedTargets`. Every key is
documented in the chart's `values.yaml`. If an entry pins fingerprints, keep
`main.securitySignals.keys` set, and compute the fingerprints again after you
rotate that key.
