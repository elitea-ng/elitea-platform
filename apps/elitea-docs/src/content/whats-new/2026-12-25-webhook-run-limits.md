---
date: 2026-12-25
---
## Limits on the runs of a webhook

A webhook for an agent or for a pipeline now has limits: 4 runs in flight, 30 runs started in 10 minutes, and, for the whole project, 10 runs in flight over all its webhooks. A call over a limit gets `429` with `Retry-After`. A run that waits for an approval is counted on its own: a webhook can have 10 of them, and the next one that would wait ends as failed with a message that says why. An administrator sets the defaults and a ceiling in the approvals section of the agent policies in the admin console, and the owner of a webhook can lower the limits of that webhook. This is available through the API now; the screens for a webhook follow. The answer of a call and the delivery record now name the version of the run and, for a release, the release id. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers).
