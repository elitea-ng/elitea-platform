# Webhooks that run tools without asking (#4559 #4560 #4587 #4588 #4589 #4591, ADR-0069)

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

**The Inbound webhooks page.** **Settings > Inbound webhooks** lists the webhooks of a project, with a dialog for run without asking, a renewal before the end of a grant, and the runs that wait. The agent and pipeline editors use the same list. The server has two new read routes for it: the tools a grant could name, and the runs that wait. They change no data and need no migration. A grant may name a daily spend limit, up to the platform maximum, which is the per-run cap of the tier times `approvals.webhook_grant_spend_multiplier`. A tool that an administrator marked as sensitive cannot be named, and a grant that names one loses it when the tool is marked later: a grant lifts only the approval of the approval policy, never a guardrail.

Three changes can affect a running installation:

1. **Old trigger addresses have ended (#4561).** The address of a trigger made before webhooks were their own resource, `/api/v2/pipeline_trigger/{project}/{token}`, now always answers one refusal, `401` with `{"error":"this webhook cannot be used"}`, with any method and any text in the two places, also for a trigger that was never revoked. The call is not looked up and does not say whether the trigger ever existed, so the events of a sender that still calls it are lost. The owner of such a sender makes a webhook, gives the sender the new address and secret, and revokes the old trigger. See the how-to *Move a sender to a webhook*. The rows of the old triggers stay as evidence and nothing reads them to serve a call. The vault entries of the old triggers (names that start with `pipeline_trigger__`) are deleted by the scheduled webhook sweep after the platform starts; the pass can be repeated and touches no other secret. The routes of the old trigger are removed: the create, read, reveal and revoke routes under `/api/v2/pipeline_triggers/prompt_lib/`, and the two administrator routes `PUT` and `DELETE /api/v2/admin/mandate_attachments/pipeline_triggers/{project_id}/{version_id}`. A call to them gets `404`. A script or an integration that used them must use the webhook routes. The editors have no row for an old trigger, and nothing that counts the live triggers of an agent (the impact of retiring it, the live binding) reads the old rows. The fault code `webhook.legacy_create_refused` is removed.
2. **Pipeline webhooks now have limits.** A webhook of a pipeline gets the same four limits as a webhook of an agent: 4 runs in flight, 30 runs in 10 minutes, 10 runs in flight for the whole project, and 10 runs that wait for an approval. A sender that called a pipeline webhook more often than that gets `429` with `Retry-After` of 60 seconds. Raise the limits of one webhook, up to the ceiling an administrator sets, if a sender needs more.
3. **The seed can make existing webhooks ask.** When an administrator has widened the rule that asks for approval after the agent has read content from outside, the seed of the approval policy applies that rule to existing webhooks. A webhook with a grant that covers a tool the widened rule now stops loses that grant, its owner gets a notice, and its runs ask for approval again. Check the approvals section of the agent policies after the upgrade, and tell owners who use run without asking.

A person who manages the webhooks of a project needs the permission `models.applications.webhooks.manage` to see every webhook, the owner column and the switch of the project. A project role made with its own permission list needs it added by hand.
