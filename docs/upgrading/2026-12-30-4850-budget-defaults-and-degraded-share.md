# Budget defaults for projects only, monthly periods only, and a degraded share that must cover its reservation (ADR-0075, #4850)

**What changed.**

1. A platform default budget (a budget rule with no project row of its own) now applies to the **project** scope only. The project's counter bounds the members together, and a member row, when one exists, is enforced as before. A member with no row, in a project with no limit, is not refused.
2. A budget rule must have the period `monthly` (or none, which is the same). The gateway has only ever counted the calendar month (UTC), so a rule with `daily`, `weekly` or `yearly` was enforced as monthly. Such a rule is now refused and shown as rejected, and the admin form offers monthly only.
3. When `LLM_BUDGET_NATS_DEGRADED_CAP_USD` is set, the chart refuses to render if that cap divided by the replica ceiling (`LLM_BUDGET_EXPECTED_REPLICAS`) is below `LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD` (0.10 USD by default). With such values every call would be refused while NATS is down. The gateway logs the same condition once when it starts and still starts. The reservation is never cut to the share.
4. A degraded-mode hold of a metered call whose settle never arrives frees its share after 10 minutes. This is now written down and tested; the behaviour is the same.

**Who is affected.** Installations that have a budget rule with a period other than monthly, and installations that set `LLM_BUDGET_NATS_DEGRADED_CAP_USD` with many replicas.

**What to do.**

- Open the model limits and rules page, find rules shown as rejected, and set their period to monthly. Until you do, such a rule limits nothing.
- If the chart now fails with a message about the degraded share, raise `llmGateway.env.LLM_BUDGET_NATS_DEGRADED_CAP_USD` to the value in the message (reservation times replicas) or more, lower `llmGateway.autoscaling.maxReplicas`, or lower `LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD` to the cost of your largest request. Example: a cap of 1 USD with 20 replicas gives 0.05 USD each, which is below 0.10 USD; use a cap of 2 USD or more.
