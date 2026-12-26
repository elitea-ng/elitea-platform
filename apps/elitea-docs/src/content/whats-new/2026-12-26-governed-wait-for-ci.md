---
date: 2026-12-26
---
## Governed runs can wait for CI

The main service now accepts a wait for CI from a run under the governed credential profile, on its GitHub toolkit's own repository. Each check goes through the credential broker, which decides and records it, and releases a read-only token for that one repository. If the grant is revoked while the run waits, the run continues with the reason `credential_use_refused` and does not keep waiting. A broker that is down for a moment only delays the check. GitHub App and access-token credentials are both supported. See [Waiting for CI in a governed run](/admin/enterprise-controls/governed-agents#waiting-for-ci-in-a-governed-run).
