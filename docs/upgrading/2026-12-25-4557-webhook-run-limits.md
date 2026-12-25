# Webhook run limits (#4557, ADR-0069)

**What changed.** The runs that an inbound webhook starts now have limits, for an agent webhook and for a pipeline webhook.
Before this change only an agent trigger was limited, and a pipeline webhook had no limit.

| Limit | Default | Ceiling |
| --- | --- | --- |
| Runs in flight, per webhook | 4 | 20 |
| Runs started in 10 minutes, per webhook | 30 | 300 |
| Runs in flight, per project | 10 | none |
| Runs that wait for an approval, per webhook | 10 | 100 |

A call over a limit is answered `429` with `Retry-After`. The fourth limit ends the next run that would wait as failed, with a message that says why.
The check reads the transcript of the runs. It is not a lock, so deliveries that arrive in the same instant can go a little over.

**Who is affected.** A sender that calls a pipeline webhook more than 4 times while the runs still go, or more than 30 times in 10 minutes, now gets `429`.
A project with more than 10 runs in flight over all its webhooks gets `429` on the next call.

**What to do.** Nothing, if the defaults fit. To change them, open the approvals section of the platform settings and set the
`webhook_*` fields (the keys are in the runtime safety page of the admin docs). The owner of a webhook can lower the limits of that webhook.
The database change is tenant migration 0277 (one new column on `inbound_webhooks`, two new columns on `inbound_webhook_deliveries`); it runs with the other migrations.
