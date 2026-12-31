# Budget defaults for projects only, monthly periods on write, and a degraded share that must cover its reservation (ADR-0075, #4850)

**What changed.**

1. A platform default budget (a budget rule with no project row of its own) now applies to the **project** scope only. The project's counter bounds the members together, and a member row, when one exists, is enforced as before.
   - In a project that has no limit of its own, a member with no row is not refused. This is the case that was always unlimited for members of such projects.
   - In a project whose own limit is larger than the platform default, or that is explicitly unlimited, each member who has no row of their own used to be capped at the platform default. That cap is gone: such a member can now spend up to the project's limit, or without a limit. To keep a cap, give those members a member budget row (Settings, Budgets, Members) with the limit you want.
2. A budget rule is written with the period `monthly` (or none, which is the same). The admin form, the governance API and the other write paths now refuse `daily`, `weekly`, `yearly` and any other word. A rule that is **already stored** with such a period is still enforced as monthly, exactly as before: its limit does not change and nothing is rewritten. The gateway logs a warning once for each such row and each change of it, and the rule is listed with the odd rules on the model limits and rules page, with the text that it is enforced as monthly.
3. When `LLM_BUDGET_NATS_DEGRADED_CAP_USD` is set, the chart refuses to render if that cap divided by the replica ceiling (`LLM_BUDGET_EXPECTED_REPLICAS`) is below `LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD` (0.10 USD by default). With such values every call would be refused while NATS is down. The gateway logs the same condition once when it starts and still starts. The reservation is never cut to the share.
4. A degraded-mode hold of a metered call whose settle never arrives frees its share after 10 minutes. This is now written down and tested; the behaviour is the same.

**Who is affected.** Installations with a member in a project whose limit is larger than the platform default (or unlimited), installations that save budget rules with another period, and installations that set `LLM_BUDGET_NATS_DEGRADED_CAP_USD` with many replicas.

**What to do.**

- If members without a row were capped by the platform default, add member budget rows for them.
- Open the model limits and rules page, find the rules listed as stored with another period, and set their period to monthly the next time you edit them. Nothing breaks if you do not: they stay enforced as monthly, but you cannot save them again with the old period.
- If the chart now fails with a message about the degraded share, raise `llmGateway.env.LLM_BUDGET_NATS_DEGRADED_CAP_USD` to the value in the message (reservation times replicas) or more, lower `llmGateway.autoscaling.maxReplicas`, or lower `LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD` to the cost of your largest request. Example: a cap of 1 USD with 20 replicas gives 0.05 USD each, which is below 0.10 USD; use a cap of 2 USD or more.
