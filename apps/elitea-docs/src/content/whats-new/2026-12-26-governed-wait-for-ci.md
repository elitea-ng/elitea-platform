---
date: 2026-12-26
---
## Governed runs can wait for CI

A run under the governed credential profile can now use its GitHub toolkit to wait for CI, and only for that. The toolkit offers `wait_for_ci` and no other GitHub tool, so a governed run cannot read files, change code or open pull requests through GitHub. The worker holds no token: the main service checks CI, and each check goes through the credential broker, which decides and records it, and releases a read-only token for that one repository. Another repository is refused. If the grant is revoked while the run waits, the run continues with the reason `credential_use_refused` and does not keep waiting. A broker that is down for a moment only delays the check. GitHub App and access-token credentials are both supported. See [Waiting for CI in a governed run](/console/enterprise-controls/governed-agents#waiting-for-ci-in-a-governed-run).
