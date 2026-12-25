---
date: 2026-12-25
---
## Limits and records for webhooks that run tools without asking

A webhook grant now has three limits: runs started per hour, uses of the named tools per day, and spend per day. When a limit is reached, the grant stops for the rest of the period, the runs of the webhook ask for approval, and the owner gets one notice. The owner also gets a notice once a day with the number of uses of the day before. Each use of a granted tool is a row in the approval ledger with the reason `webhook_grant`, the grant, the webhook, the tool and the target of the call. A project administrator who withdraws a grant, or every grant of the project, also stops the runs that carry it. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#run-without-asking).
