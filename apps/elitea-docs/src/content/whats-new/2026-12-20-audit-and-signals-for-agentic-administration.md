---
date: 2026-12-20
order: 1
---

## Audit and signals are ready for agentic administration

The audit trail and the security signals can now record what an agent does as an administrator, ahead of the feature that lets an AI client administer Elitea over MCP. Admin audit rows have room for the fields that say an agent made a step and through which client, plan and approval, and they are covered by the tamper-evident chain from a new form, v4: every earlier row still verifies. Five new security signal types cover a client being authorized, a call being refused, a critical change applied from a client, a confirmation declined, and a burst of refusals from one person and client. The export maps them to OCSF, with a new Authorize Session class. Nothing raises them yet, so nothing changes for your SIEM today.
