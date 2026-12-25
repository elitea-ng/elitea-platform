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

**What to do.** Nothing, if the defaults fit. To change the platform defaults, open the approvals section of the agent policies in the admin console and set the
`webhook_*` fields (the keys are in the runtime safety page of the admin docs). The owner of a webhook can lower the limits of that webhook. The per-webhook limits are set through the API now (`max_in_flight`, `max_per_window`, `max_waiting_approval` on the webhook); the screens for a webhook follow.
The database change is tenant migration 0277 (one new column on `inbound_webhooks`, two new columns on `inbound_webhook_deliveries`); it runs with the other migrations. The two id columns take the type that the ids have in your database at that time, so it is safe before and after the switch to GUIDs.
