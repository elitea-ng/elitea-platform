# Analytics: the Users detail answers real activity (#2478, ADR-0058)

**What changes.**

- `GET /api/v2/elitea_core/analytics_user_detail/prompt_lib/{project_id}?user_id=<id>`
  (and the same handler under `analytics_users` with `user_id`) used to answer
  an empty stub. It now answers the person's activity in the window:
  `entity_name` (name, else email), `daily_usage` (one row per UTC day:
  `date`, `llm`, and `tool` when tool calls are recorded), `tools` and
  `agents`.
- A dimension not recorded for the window is stated, not shown empty:
  `tool_dimension_available` / `agent_dimension_available` are `false` and the
  `tools` / `agents` key is absent. Present and empty means the person had
  none.
- `agents` rows now have the Agents tab's row shape (`application_id`, `name`,
  `run_count`, ...), and `tools` rows the Tools tab's.
- A `user_id` that is not a positive integer answers `400` with
  `code: bad_user_id` (it used to answer the stub).
- The web client now sends the screen's date range with the detail request.

**Who is affected.** Clients of the detail endpoint. The web client is updated
in the same release.

**What to do.** Nothing for the web client. A script that read the old stub
should read the flags before the lists. The reads use the existing
`(project_id, occurred_at)` index of `gateway.llm_request_logs` and the
`(project_id, started_at)` index of `elitea_runtime.tool_call_records` over
the requested window; no migration and no new index.
