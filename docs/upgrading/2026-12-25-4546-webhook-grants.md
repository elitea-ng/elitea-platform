# Webhooks that run tools without asking (#4559 #4560 #4587 #4588, ADR-0069)

**What changed.** The owner of an agent webhook can make a grant that lets named tools run without asking. The platform has a new setting, **Webhook Grants** (`approvals.webhook_grants`), in the approvals section of the agent policies. It is `forbidden` by default, and each project has a switch that is off by default. Nothing changes until an administrator sets it to `allowed` and a project turns it on.

| Setting | Default | Range |
| --- | --- | --- |
| `approvals.webhook_grants` | forbidden | `allowed` or `forbidden` |
| `approvals.webhook_grant_max_runs_per_hour` | 20 | 1 to 1000 |
| `approvals.webhook_grant_max_uses_per_day` | 100 | 1 to 10000 |
| `approvals.webhook_grant_spend_multiplier` | 10 | 1 to 1000 |
| `approvals.webhook_grant_default_days` | 30 | 1 to 365, at most the longest grant |
| `approvals.webhook_grant_max_days` | 90 | 1 to 365 |

Setting **Webhook Grants** back to `forbidden` ends every grant.

**Migrations.** Tenant migration 0279 and shared migration 0441 run with the other migrations. They add columns and empty tables, an index on the replay table, and an index on the run chains. They wait at most 5 seconds for a lock and are tried again if they do not get it.

**What to do.** Nothing, unless you want webhook grants. Before you set **Webhook Grants** to `allowed`, tell owners and administrators:

- A grant covers only tools that write or send. A delete, a payment and a code run always ask. An agent at the critical tier, an agent that calls another agent, and a version with two toolkits of one name cannot have a grant.
- A toolkit with a list of allowed targets needs that list set before an owner can name its tools.
- Making a grant replaces the secret of the webhook with no overlap. The owner must update the sender at once.
- A webhook with a grant keeps one small row for each signed delivery until its secret changes. A scheduled job deletes the rows that are past their end.
- When a grant ends, its running runs are stopped within minutes, and a call that is already in progress can finish. A call that starts after the grant has ended asks a person, because the worker checks the grant with the platform at each granted call.

**The payload counts as an untrusted read (#4558).** Every run that an inbound webhook starts now begins with the flag "read untrusted content" already raised, whether the webhook holds a grant or not. Under the platform defaults nothing changes, because the approval policy already names the tools that send, delete or pay at the high and critical tiers. If an administrator made the read-untrusted-then-act rule wider than the approval policy (a lower tier on the rule, or a kind of tool taken out of the policy), a webhook that held no grant now stops at such a tool from its first call, where it used to stop only after a tool result. Those runs wait for approval and the limit of 10 waiting runs per webhook applies. To find the webhooks this touches, list the deliveries that are waiting for approval after the upgrade.

**Upgrade order.** Roll out the worker before elitea-main. The command that Main signs for a webhook run now carries a new field, `run_origin`. A worker from an earlier release refuses a command with a field it does not know, with an incompatible-version answer, so such a worker cannot run a webhook run until it is replaced. The run is not started without the flag. Every other run is unchanged byte for byte, so only webhook runs wait out the window. An old Main with a new worker sends no field and the worker starts those runs as before.

**The worker checks a webhook grant at each call (#4588).** The grant that the platform sends to the worker now says that it is the grant of a webhook (`UnattendedGrantV1.webhook_grant`), and the worker asks the platform at every granted call over a new internal call, `RuntimeContentService/UseWebhookGrant`. Roll out the worker before elitea-main, as for the run origin above: a worker from an earlier release refuses the new field and cannot run a webhook run that holds a grant until it is replaced. A platform from an earlier release does not set the field, so a new worker applies those grants as before. Nothing else needs action.
