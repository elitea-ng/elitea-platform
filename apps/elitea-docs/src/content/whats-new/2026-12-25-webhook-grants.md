---
date: 2026-12-25
---
## The owner of a webhook can let named tools run without asking, from a new Inbound webhooks page

The owner of an agent webhook can now make a grant for it. The grant names up to 16 tools that write or send, an end date, and the places the tools may reach. The runs of the webhook then use those tools without a person to approve each call. A grant is for one released version and a webhook that signs each request. Making a grant replaces the secret of the webhook at once, and a webhook with a grant keeps the keys of its signed deliveries for as long as its secret is valid.

An administrator sets **Webhook Grants** in the approvals section of the agent policies. It is `forbidden` on a new installation, and each project must also turn it on. The platform checks the grant again before every run. When the version, the tools, the owner, the secret, the way the webhook is signed or a rule of the platform has changed, the grant ends, the owner gets a notice, and the run asks for approval again.

A grant has three limits: runs per hour, uses of the named tools per day, and spend per day. The owner may lower the spend limit and never raise it above the platform maximum, which the dialog shows. Each use is a row in the approval ledger. The owner or a project administrator can withdraw a grant, and the runs that started under it are stopped.

**Settings > Inbound webhooks** lists the webhooks of a project: what each one runs, its owner (for an administrator), and whether it runs without asking. Runs that wait for an answer are on an **Action needed** card, and only the owner of the webhook can answer them. The owner makes a grant in a dialog that shows each tool a run would stop at and says why a tool cannot be named. A tool that an administrator marked as sensitive cannot be named: a grant lifts only the approval of the approval policy, never a guardrail. Making a grant replaces the secret and shows the new one once. The box with the warning that private data can be posted to a place the outsider can read is not ticked for you. The owner can renew a grant before it ends. A grant that has ended is never revived, so the owner makes a new one. Withdraw, Withdraw all and the project switch ask before they act. The agent and pipeline editors use the same list. The address of a trigger made before webhooks were their own resource stopped answering with the upgrade; [Move a sender to a webhook](/how-tos/credentials-toolkits/move-a-sender-to-a-webhook) tells how to give the sender a new address.

The worker checks the grant with the platform at every granted call, so a call that starts after the grant has ended, or at a limit of the day, asks a person. The payload of a webhook counts as an untrusted read from the first call of every run it starts.

The address of an old pipeline trigger (`/api/v2/pipeline_trigger/...`) now answers the single refusal of an unknown webhook for every call, and the vault secrets of the old triggers are deleted. The old routes that made, read and revoked such a trigger, and the editors' row for it, are removed. Move each sender to the address of a webhook.

See [The Inbound webhooks page](/how-tos/credentials-toolkits/inbound-webhooks-page), [Run without asking](/how-tos/credentials-toolkits/run-without-asking) and [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-without-asking).

A webhook can also continue a handed-off chat thread, or ask for an early check of a wait for CI. Both are made through the API with `target_kind`, are listed on the Inbound webhooks page in words, and never take a grant of run without asking. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-on-a-handed-off-workspace).
