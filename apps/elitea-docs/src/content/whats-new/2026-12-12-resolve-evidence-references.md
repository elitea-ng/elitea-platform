---
date: 2026-12-12
---
## Follow an evidence reference from your SIEM

**A reference opens one step, with an audit.** A security signal exported with a reference token can now be followed to the step content it points to. A project member with `runs.evidence.read` follows it in the project. A Security auditor who is not a member follows it on a central route, with a reason code such as `incident_investigation`. The answer is only the step side the signal points to, never the rest of the run.

**Every read is recorded.** Each read is written to the audit trail before the content is returned, and a read that cannot be recorded is refused. A central read also writes a security audit event with the reason code and raises an `access.evidence_read` signal. See [Reconstruct an agent run](/console/enterprise-controls/reconstruct-a-run#follow-an-evidence-reference-from-your-siem).
