# Agent Evaluation: run verdict and usage by user, tools and health (#4144, #4145)

**What changed.** Client contract 1.144 adds fields and removes none.

- A run in `GET /elitea_core/eval_runs/...` and in the scorecard
  (`GET /elitea_core/eval_results/...`) has `summary`: `verdict`, `reasons` and
  the case counts. The answers to starting and cancelling a run do not have it.
- `GET /elitea_core/eval_run_analytics/...` also returns `by_user`, `tools`,
  `health` and `step_coverage`. The rows of `by_user` and `by_model` have their
  own `settlement`, and the usage figures have `cache_read_tokens` and
  `cache_write_tokens`.
- `by_model` of an evaluation run now has every model call of the run. Calls that
  resolved no model have a row with an empty `provider` and `model`.

**Who is affected.** API clients that read an evaluation run. The routes and
their permissions are the same: `eval_run_analytics` still needs the permission
to read runs and `models.monitoring.tracing.view`. Its answer now names users,
as the user analytics do for the same permission.

**What to do.** Read a verdict or a reason you do not know as "no verdict", and
never as a pass. Accept a `by_model` row with an empty name. There is no
migration, and older runs have a verdict too, because it is computed from the
stored results.
