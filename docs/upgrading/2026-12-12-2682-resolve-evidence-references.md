# Evidence references: the resolve routes (#2682)

**What changes.**

- Two new routes follow the reference token (`signal.evidence.ref`) of an
  exported security signal to the step side it names:
  `POST /api/v2/elitea_core/evidence_references/prompt_lib/{project_id}/resolve`
  (`runs.evidence.read` in the project) and
  `POST /api/v2/admin/evidence_references/administration/resolve`
  (`runs.evidence.read` in the administration mode, the right to view the
  signal, and a `reason_code`).
- A central read writes the new security audit event type
  `ai.elitea.security.v1.evidence.read` (OCSF API Activity) and raises an
  `access.evidence_read` signal. Both reach your SIEM through the existing
  export streams. A receiver should accept the new event type.
- The built-in Security auditor role already holds `runs.evidence.read`
  and `security.signals.view` in the administration mode, so it can use the
  central route as soon as you upgrade.
- Every read writes an access row in the Audit Trail (action
  `POST resolve evidence reference`) that names the step side and, when
  given, the reason code.
- Contract 1.115.

**Who is affected.** Nobody needs to act. A deployment that does not want
Security auditors to read step content should remove `runs.evidence.read`
from that role.

**No migration.** The routes read the existing ledger and run step tables.
