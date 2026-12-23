---
date: 2026-12-23
---
## Governed credential audit rows now name the use grant

With enterprise credential governance on, the security audit rows of a credential use (`credential.use` decisions and `credential.redeem` redemptions) already named the agent identity. They now also carry `grant_ref`: the use grant the decision judged, also on a refusal for a revoked, suspended or expired grant. A refusal because no grant exists has an empty `grant_ref`. Rows written earlier keep an empty value. The runbook has a [staging proof](/deployment/credential-governance-runbook#prove-it-on-a-staging-cluster), and says that a governed agent reaches GitHub through a GitHub MCP server, because the governed catalogue has no native GitHub provider.
