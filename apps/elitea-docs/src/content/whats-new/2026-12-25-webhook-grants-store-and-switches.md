---
date: 2026-12-25
---
## Switches for webhooks that run tools without asking

An administrator can now decide whether the owner of an inbound webhook may let named tools run without asking. The setting **Webhook Grants** is in the approvals section of the agent policies, and it is `forbidden` on a new installation. A project must also turn webhook grants on for itself. Turning a switch off ends the grants it covers: the next run of the webhook asks for approval again, and the owner gets a notice. This change adds the settings, the limits and the storage. The owner cannot make a grant yet; that follows. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-without-asking).
