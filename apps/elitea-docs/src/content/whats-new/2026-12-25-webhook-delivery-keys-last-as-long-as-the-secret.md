---
date: 2026-12-25
---
## Delivery keys of a webhook can last as long as its secret

A signed delivery that an inbound webhook accepted is remembered, so a copy of it starts no second run. Until now the platform forgot it after 72 hours. A webhook that is allowed to run tools without asking now keeps the key for as long as its secret is valid. A body that someone captured and sends again a month later is still refused as a repeat. A rotation keeps the keys until the overlap ends. A regeneration or a revoke ends them at once. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
