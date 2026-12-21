# Agent Evaluation: billed cost, usage per agent and step detail (#4142, #4147, #4149, #4154, #4163)

**What changed.** Client contract 1.142 adds fields and removes none.

- `GET /elitea_core/eval_run_analytics/...` returns `settlement`,
  `agent_settlement` and `judge_settlement` on the run, and the last two on each
  case. `billed_nano_usd` is present only when `state` is
  `evaluation.cost_settled`. A case can also have `by_agent`.
- The steps in `evidence.trajectory` can have `agent_depth`, `agent`,
  `parent_seq` and, for a tool step, `input` (its masked arguments). A case can
  have `evidence.final_answer_ms`.

**API clients.** Read a state you do not know as unknown, and never read a
missing amount as zero. `total_cost` is still the estimate at the catalogue rate.

**Operators.** There is no migration. Main and the worker can be upgraded in
either order. Nested steps, usage per agent and the final-answer time need the
new worker; runs from an older worker show a flat list and no split.

**Store tool outputs in the results** now also keeps the masked arguments of
each tool step. Saved run limits that have it on keep arguments from the next
run. To keep them out, switch it off. The permission to read the run evidence is
needed to see them, as for the outputs.

The billed cost reads the request log and the usage ledger of the LLM gateway. A
run whose request log rows are gone has no figures, as before.
