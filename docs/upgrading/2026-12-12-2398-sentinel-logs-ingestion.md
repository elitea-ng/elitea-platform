# Audit export: Logs Ingestion API targets for Microsoft Sentinel (#2398)

**What changes.**

- A webhook sink takes two new options, `dataCollectionRuleId` and
  `entraTenantId`, for a target under `ingest.monitor.azure.com` (the
  Azure Monitor Logs Ingestion API). Both are required for such a target.
  The rule id must be the one in the URL's
  `/dataCollectionRules/<id>/streams/<stream>` path. Such a sink must use
  `oauth2_client_credentials` with an Entra ID token endpoint
  (`login.microsoftonline.com/<tenant>/…`), and the tenant must be the one
  in `tokenUrl`. Only the public Azure cloud is recognised. A definition that breaks one of these rules is refused at
  start (an operator sink) or at save (an administrator sink, reason
  `invalid_sink_definition`).
- On any other target the two options are refused. Before, both were
  refused on every target, so an allowlist entry for a Logs Ingestion host
  could never be matched by an administrator sink.
- A webhook sink with a Logs Ingestion target adds
  `api-version=2023-01-01` to the URL of each call. A target still may not
  hold a query string.
- No migration. The client contract changes only in the description of the
  sink `options`.

**Who is affected.** Operators and administrators who configure an export
sink for Microsoft Sentinel through the Logs Ingestion API. No sink of
another target changes. A Logs Ingestion sink could not be configured
before (its URL needs `api-version`, which the sink refused), so no
existing sink breaks.

**What to do.** Follow [Microsoft Sentinel](/integrations/siem/microsoft-sentinel):
set both options on the sink and leave `api-version` out of the URL. For
an administrator sink, the `main.auditExport.allowedTargets[]` entry of the
endpoint host pins the same two ids.

**Rollback.** An older release refuses a sink with the two options at
start. Remove the Logs Ingestion sink before you roll back.
