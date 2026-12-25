---
date: 2026-12-25
---
## The owner of a webhook can let named tools run without asking

The owner of an agent webhook can now make a grant for it. The grant names up to 16 tools that write or send, an end date, and the places the tools may reach. The runs of the webhook then use those tools without a person to approve each call. A grant is for one released version and a webhook that signs each request. Making a grant replaces the secret of the webhook at once, so a request that was signed under the old secret cannot be sent again.

The platform checks the grant again before every run. When the version, the tools, the owner, the secret, the way the webhook is signed or a rule of the platform has changed, the grant ends, the owner gets a notice, and the run asks for approval again. The owner or a project administrator can withdraw a grant, and a run that started under it is stopped. A project administrator can also withdraw every grant of the project at once. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-without-asking).
