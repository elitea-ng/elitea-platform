# Agent Evaluation: billed cost, usage per agent and step detail (#4142, #4147, #4149, #4154, #4163)

**What changed.** Client contract 1.143 adds fields and removes none.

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

**Tool inputs are now stored: check your saved run limits.** The setting
**Store tool outputs in the results** is now named **Store tool inputs and
outputs in the results** (`store_tool_outputs` in the API, unchanged). Where it
is on, an agent run also stores the input of each tool step, with secrets and
personal data masked and at most 1000 characters. Masking works on recognised
forms (secret names, credentials, email addresses, phone and card numbers):
other text, such as a person's name in a query, is kept. The setting is on by
default, so this starts without any action, from the first run after the
upgrade, for:

- saved run limits (suites) that already have the setting on, or never set it;
- agent runs started with no saved run limits.

To store no inputs, switch it off in **Run limits**. This also stops storing the
outputs: there is one setting for both. Runs that ended before the upgrade do not
get inputs. The permission to read the run evidence is needed to see them, as for
the outputs.

**Model step times read longer: do not compare them across the upgrade.** The
worker now starts a model step when it sends the request. Until now it started
at the first part of the answer, so the wait for the first token was missing,
and an answer that arrived in one piece read 0 ms. The models are not slower.
Update a query, dashboard or alert that uses these times:

- `started_at` of `model_call` steps in the run evidence API and in the audit
  export to your SIEM, and `duration_ms` of these steps in an evaluation
  trajectory;
- the start of a model step in the chat trace: "Thought for ..." in the web app
  and the step times in the web and mobile apps and in the run history.

The time of a run, a tool call and an evaluation case, the time limits, the
Analytics page and the metrics and request log of the LLM gateway do not change.
Neither do the steps of local desktop turns, which already started at the request.
Stored steps keep their old times. `evidence.final_answer_ms` is new in this
release, so an evaluation run from before it has none and is not compared on it.
The change comes with the worker: during a rolling upgrade, old workers still
write the old times.

The billed cost reads the request log and the usage ledger of the LLM gateway. A
run whose request log rows are gone has no figures, as before.
