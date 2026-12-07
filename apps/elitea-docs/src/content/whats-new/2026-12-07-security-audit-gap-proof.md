---
date: 2026-12-07
---
## Prove nothing was withheld from the security audit export

Security audit events sent to your SIEM now carry the receiver's delivery sequence and are covered by the hourly signed checkpoints, like the Audit Trail. Your SIEM team can check with the verification script that no security audit event was withheld and none was cut from the end. See [Signed chain checkpoints](/reference/audit-event-schema#signed-chain-checkpoints).
