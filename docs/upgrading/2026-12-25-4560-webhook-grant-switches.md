# Switches for webhooks that run tools without asking (#4560, ADR-0069)

**What changed.** The platform has a new setting, **Webhook Grants** (`approvals.webhook_grants`), in the approvals section of the agent policies. It is `forbidden` by default.
A project has a matching switch that is off by default. The owner of an inbound webhook can let named tools run without asking only when both allow it.
This change adds the settings, their limits and the storage. The owner cannot make a grant yet.

| Setting | Default | Range |
| --- | --- | --- |
| `approvals.webhook_grants` | forbidden | `allowed` or `forbidden` |
| `approvals.webhook_grant_max_runs_per_hour` | 20 | 1 to 1000 |
| `approvals.webhook_grant_max_uses_per_day` | 100 | 1 to 10000 |
| `approvals.webhook_grant_spend_multiplier` | 10 | 1 to 1000 |
| `approvals.webhook_grant_default_days` | 30 | 1 to 365, at most the longest grant |
| `approvals.webhook_grant_max_days` | 90 | 1 to 365 |

The switch is not `approvals.unattended_grants`, which stays as it was.

**Who is affected.** Nobody on upgrade: every webhook asks for approval as before. After a later change lets owners make grants, a deployment that sets **Webhook Grants** to `allowed` also lets each project turn it on.
Setting **Webhook Grants** back to `forbidden` ends every grant. The next run of each webhook asks again, and each owner gets a notice.

**What to do.** Nothing, unless you want webhook grants. To allow them, set **Webhook Grants** to `allowed` in the approvals section of the agent policies in the admin console, then let the projects turn them on.
The scheduled job of the webhook secrets also ends the grants that reached their end date. The tables were added by tenant migration 0279 and shared migration 0441, described in the note for #4559.
