---
date: 2026-12-25
---
## The owner of a webhook can let named tools run without asking

The owner of an agent webhook can now make a grant for it. The grant names up to 16 tools that write or send, an end date, and the places the tools may reach. The runs of the webhook then use those tools without a person to approve each call. A grant is for one released version and a webhook that signs each request. Making a grant replaces the secret of the webhook at once, and a webhook with a grant keeps the keys of its signed deliveries for as long as its secret is valid.

An administrator sets **Webhook Grants** in the approvals section of the agent policies. It is `forbidden` on a new installation, and each project must also turn it on. The platform checks the grant again before every run. When the version, the tools, the owner, the secret, the way the webhook is signed or a rule of the platform has changed, the grant ends, the owner gets a notice, and the run asks for approval again.

A grant has three limits: runs per hour, uses of the named tools per day, and spend per day. Each use is a row in the approval ledger. The owner or a project administrator can withdraw a grant, and the runs that started under it are stopped. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-without-asking).

The worker checks the grant with the platform at every granted call, so a call that starts after the grant has ended, or at a limit of the day, asks a person. The payload of a webhook counts as an untrusted read from the first call of every run it starts.

The address of an old pipeline trigger (`/api/v2/pipeline_trigger/...`) now answers the single refusal of an unknown webhook for every call, and the vault secrets of the old triggers are deleted. Move each sender to the address of a webhook first.
