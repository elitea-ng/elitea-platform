---
date: 2026-12-07
---
## Signed checkpoints prove your SIEM got every audit event

Each audit export receiver now gets an hourly signed `chain.checkpoint` that vouches for the last events it was sent. With the deployment's public keys (`elitea-main checkpoint-public-keys`) and the script `tools/audit-export-verify/verify.mjs`, your SIEM team can prove that no range of events was withheld and nothing was cut from the end, on identified and pseudonymous sinks alike. New Audit Trail rows also no longer store an email address. See [Signed chain checkpoints](/reference/audit-event-schema#signed-chain-checkpoints).
