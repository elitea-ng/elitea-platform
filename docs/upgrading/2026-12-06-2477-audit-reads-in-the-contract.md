# Audit Trail reads in the API contract (#2477, ADR-0058 E10.5a)

**What changes.**

- The five Audit Trail reads are now in the OpenAPI document
  (`services/elitea-main/api/openapi/v2.yaml`): `listAuditSpans`,
  `listAuditTraces`, `getAuditSpanHeatmap`, `getAuditTraceHeatmap` and
  `listProjectUserActivity`, each with schemas and an example answer. The web
  client has generated hooks for them; the Audit Trail page keeps its own
  client until a later release.
- The client contract is 1.74. The new operations are admin operations, not
  `client` ones, so native clients see no change.
- The routes, their permission (`models.admin.audit_trail.view`) and their
  answers are unchanged. No migration runs.

**Who is affected.** Nobody needs to act. Scripts that call these routes can
now be checked against the OpenAPI document.

**What to do.** Nothing.
