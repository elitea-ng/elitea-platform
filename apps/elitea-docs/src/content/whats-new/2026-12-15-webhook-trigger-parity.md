---
date: 2026-12-15
---
## Pipeline webhooks: a payload for the run, a type choice, and a schedule warning

A webhook call that starts a pipeline now gives the run a first message, `[Webhook triggered: custom]`, followed by the request body as untrusted data (capped at 64 KiB, the same as for agents). A custom sender can present its secret as `X-Webhook-Token`. **Triggers & schedules** now has a **Webhook type** choice (Custom, GitHub, GitLab) with the headers each one needs, and the schedule card warns you when the pipeline has a human-input node that a scheduled run cannot answer. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
