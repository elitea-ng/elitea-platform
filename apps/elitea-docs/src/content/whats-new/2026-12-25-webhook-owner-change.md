---
date: 2026-12-25
---
## Change the owner of a webhook

A project administrator can now see every webhook of the project, pause another member's webhook, and change its owner. The new owner must accept first, and the webhook runs for nobody while it waits. When the change takes effect, the webhook asks before a step that needs an approval, its grants are void, and its secret is replaced and shown once to the new owner. An administrator who makes themself the owner needs no acceptance. A suspended webhook stays stopped until someone resumes it. This is available through the API now. The screens for it follow, with the project page for webhooks. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
