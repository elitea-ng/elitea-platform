---
date: 2026-12-22
order: 4
---

## Credential governance mode in the console, and a second approver for delegations

**Admin › Agents and governance › Agent registry** has an **Overview** tab for the credential governance mode (**Off**, **Audit only**, **Enforce**). It shows the revision, the history and the would-deny events, runs a preflight, and shows what **Enforce** would refuse before a second person confirms. See [Credential governance](/deployment/credential-governance#change-the-mode-in-the-console).

A new setting in **Agent policies › Delegation** can require a second approver for a delegation grant. The proposer sees **Approve** disabled with the reason, and the server refuses the approval. It is off by default. See [A second approver](/console/enterprise-controls/least-privilege-and-trust#a-second-approver).
