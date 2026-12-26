# Approval policy: the default applies without a save (#1498, ADR-0041)

**What changed.** Until now the approval policy by risk tier and tool category applied only after an administrator saved
**Agent rules > Approval Policy** once. Now it applies from the first start. A deployment that never saved the section gets the
defaults: a call of a `delete`, `external_send` or `payment` tool asks a person for approval when the agent has the `high` or
`critical` risk tier. Agents of the `low` and `medium` tier ask for nothing new. The "read untrusted, then act" rule, whose default
tiers are `high` and `critical`, is on from the start as well; with the default policy it adds no approval, because these tiers
already ask for those three categories. A saved section is used as saved. A tier that an administrator saved with an empty list
stays empty. An approval escalation of a security signal response still adds its categories on top.

**Who is affected.** Every deployment that never saved the Approval Policy section and has agents of the `high` or `critical`
tier. A run of such an agent that reaches a `delete`, `external_send` or `payment` tool now stops for an approval. A run that nobody
watches (a schedule, a webhook, a pipeline run) follows the setting **Agent rules > Approvals > Unattended Default** (or the setting of the
schedule or webhook): with `fail` the run ends, with `notify_and_wait` it waits for its owner and ends if nobody answers in time, and with `skip` the
step is skipped and the run goes on. A webhook owner can let named tools run without asking
with a grant. Nothing changes for agents of the `low` and `medium` tier, and nothing changes for a deployment that saved the section.

**What to do.** Look at the `high` and `critical` agents that run on a schedule or by a webhook, and give the tools they need a
grant, or set the unattended default that fits. To keep the behaviour of earlier releases, open **Agent rules > Approval Policy**
and save the four lists `Low Tier: Categories That Need Approval`, `Medium Tier: ...`, `High Tier: ...` and `Critical Tier: ...` empty, and save
**Tiers With the Read Untrusted, Then Act Rule** empty. A saved empty list is kept as it is. The Sensitive Action Tools list of the
Guardrails section still applies. An upgrade from a release before 9.0.0 stops every service and starts all of them at the new
version, so no worker of an earlier release receives the policy. If you roll out the main service before the workers by hand
(`main.migrations.enabled: false`, a database that is already converted, or workers that you run outside the chart), update every
worker first.
