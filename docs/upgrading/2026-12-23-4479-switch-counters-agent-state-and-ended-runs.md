# The switch to GUIDs: budget counters, agent state and runs it ends (#4479, #4481)

**What changed.** The command `elitea-migrate switch` gets three more parts.

- It copies every budget counter in NATS (`gateway.budget.counter.<scope>.<scope_id>.<period>`) to a subject with the GUID of the project, and compares the counters with the ledger `gateway.llm_budget_accumulators`. The copy is exact and counts nothing twice, also when the command is stopped and started again. The old subjects stay for 14 days, as the way back. The command reads and writes the counter stream with the identity of the gateway, so it needs the gateway's NATS settings (`GATEWAY_NATS_URL` and `GATEWAY_NATS_TLS_*`), or the flag `-no-budget-counters` when no gateway counters exist. It refuses to start when a counter is more than the tolerance (`-budget-tolerance-usd`, default 0.01) above its ledger row, because then spend that was not written to the ledger yet would be lost.
- It deletes the sessions of the agent worker and changes the project columns of the agent-state database to GUIDs (`AGENTSTATE_DATABASE_URL`). Rows of sandbox jobs, dispatches, failure details, skill outputs and compiled snapshots are converted in place, and rows of a project that no longer exists are removed.
- It ends every open or paused run with the reason `platform_upgrade` (shared migration 0431 adds it). The web chat shows "Run ended by an upgrade" and that the run can be started again.

**Who is affected.** Operators who run the switch. People see the new text in the chat once, after the switch.

**What to do.** Nothing before the switch is announced. When you run it, give the command the gateway's NATS client files and `AGENTSTATE_DATABASE_URL`, and run `elitea-migrate switch -check` first: it lists the counters that are above their ledger row.
