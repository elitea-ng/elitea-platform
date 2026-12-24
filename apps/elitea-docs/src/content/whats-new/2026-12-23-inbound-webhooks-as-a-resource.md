---
date: 2026-12-23
---
## Inbound webhooks: many per version, rotation with an overlap

A version can now hold many named inbound webhooks. Each is addressed by its GUID, `/api/v2/hooks/<id>`, has its own owner and secret, and can be listed, changed, paused, resumed, moved to another version of the same agent, or revoked. The secret is shown once. **Rotate** keeps the previous secret working for 24 hours by default (7 days at most) so you can update the sender without a gap, and **Regenerate** cuts the old secret at once. The platform checks the connections of the version for the owner before it makes a webhook or moves it. Each list shows at most 500 webhooks and says so when there are more. The hook route answers every unknown address in the same way. The old route that made one trigger per version now answers 409 for a new trigger; existing triggers keep working. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
