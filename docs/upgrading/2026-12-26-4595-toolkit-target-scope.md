# Toolkit target scope (#4595, ADR-0044 amendment 2)

**What changed.** The platform has a new setting, **Toolkit Target Scope** (`catalogue.toolkit_target_scope`), in Agent rules, Connector Catalogue. It is `open` or `required`. The default is `open`. A new install and an upgrade both keep `open`, so no toolkit save changes unless you set it.

With `required`, a GitHub, Bitbucket, Azure DevOps or qTest toolkit that can write is saved only with a list of allowed targets. A save without a list is refused with the code `toolkit.allowed_targets_required`. A toolkit that is already saved keeps running. Only the next save of its settings or type is refused.

**Migrations.** One, additive: 0444 adds a text column, `resolved_target`, to the approval ledger. The setting itself is stored with the other platform settings, and an absent value is `open`. Nothing is needed from you.

**What to do.**

- If you run the governed credential profile, this setting is `required` for you after the upgrade, whatever it says. A save of a toolkit of these types with no list is refused from then on. Run the report first, and add a list to each toolkit it names, so that nobody meets the refusal in the middle of a change:

  ```bash
  kubectl exec deploy/elitea-main -- /elitea-main toolkit-targets-report
  ```

- If you do not run the governed profile, do nothing. Run the same report before you set the value to `required`. It is also on **Admin › Toolkits**, in the section **Allowed targets**.
- The report prints JSON. It lists the toolkits with no list, the tool calls of the last 30 days for each, and the targets that records hold. The step record of a tool call does not hold its target, so the report counts those calls and says that their target is not recorded.
- Upgrade elitea-main before the workers, or together with them. The chart does this under Argo CD (the worker is in sync wave 1, elitea-main is in wave 0), but a plain Helm upgrade rolls both at the same time. A new worker adds the field `resolved_target` to the card of a parallel branch, and an older elitea-main refuses that card. In that time only a parallel branch that waits for approval is affected.
