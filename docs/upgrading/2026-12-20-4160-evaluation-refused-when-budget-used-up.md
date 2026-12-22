# Agent Evaluation: a run is refused when the project budget is used up (#4160)

`POST /eval_runs` now answers `402 Payment Required` with the budget as the
reason when the project has an enforced monthly budget that is used up, and no
run is created. Before, the run started, every case was refused by the LLM
gateway, and the run ended "finished, No score" with only the status code on
each case.

**Who is affected.** Callers that start runs through the API or the release gate
(a change request whose gate cannot start fails with this reason), and
operators who enforce project budgets.

**What to do.** Raise the project's monthly limit or wait for the month to reset,
then start the run again. The check reads the durable budget the gateway
records (`gateway.project_budget` and `gateway.llm_budget_accumulators`), so a
project a few calls under its limit can still start a run; the gateway then
refuses a call, and the run stops at that case with the same reason (errored,
the cases scored so far kept). A budget that is not enforced never refuses a run.
