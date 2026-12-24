---
date: 2026-12-23
---
## Webhooks in the agent and pipeline editors

The agent editor has a **Webhooks** section, and the pipeline editor lists webhooks in **Triggers & schedules** and in the **Trigger** list of the **Entrypoint** node. You can create a webhook with a name, a sender (custom, GitHub or GitLab) and a way to prove the call, and the address and the secret are shown once with a copy button. From the row you can pause, resume, rotate the secret with an overlap, regenerate it, move the webhook to another version, or revoke it after a confirmation. A suspended webhook says why and what to do. If a connection of the version needs a person to sign in, the list names it and nothing is created. A trigger made before this change stays in the list, marked **Ends at the switch**, with its last call, and can only be revoked. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
