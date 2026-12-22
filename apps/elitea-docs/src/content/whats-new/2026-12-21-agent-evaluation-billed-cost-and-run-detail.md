---
date: 2026-12-21
order: 4
---

## Agent Evaluation: billed cost, usage per case and agent, and nested steps

The scorecard now shows what a run was **billed**, from the usage ledger, beside the estimate. The cost reads **Settling** until every model call is billed, then **Settled** with the amount. When it cannot be determined, it reads **Unknown** with the reason, never $0. Cost limits and the cost comparison use the billed cost and give no verdict while it is settling.

A new **Usage per case** card shows the tokens, billed cost and model calls of every case, also of one that timed out, and for an agent run the part of each sub-agent. In the **Trajectory** card, the steps of a sub-agent are nested under the step that started it, and a tool step shows its input with secrets and personal data masked. **Final answer p50** shows how long the agent took to write its answer, and is compared with the previous run. See [Agents](/menus/agents).

**The setting that stored tool outputs now also stores tool inputs.** It is now named **Store tool inputs and outputs in the results**. Saved run limits that already have it on start to store masked inputs with the first run after the upgrade, and so does an agent run with no saved limits. Switch it off in **Run limits** to store neither.

**Model step times read longer than before.** A model step now starts when the request is sent, not at the first word of the answer, in run evidence, evaluation trajectories and the chat steps. The models are not slower. Do not compare these times with runs from before the upgrade.
