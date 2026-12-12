# Blocked notice: refused tool calls and runs a suspension stops (#2681, ADR-0058 E6.9)

**What changed.**

- The worker now sets `response_metadata.blocked_notice` on the
  `agent_tool_error` frame of a chat agent's tool call that a control
  refused: `tool_denied` (the deployment's toolkit policy, the agent's tool
  limit, the approved connector catalogue, a sub-agent grant, the unattended
  policy), `egress_refused` (the run's egress policy refused a host), or
  `approval_rejected` (a person rejected the call). The kind comes from the
  refusal, never from the error text. The frame's `content` is
  "The tool call was not run." when the result had no error text of its own.
- A tool call a person rejected in the approval card was an `agent_tool_end`
  with the structured `sensitive_tool_blocked` result. It is now an
  `agent_tool_error` with the same `tool_output`. The model receives the
  same result as before.
- Main sets the tool notice's `reported` from the security signals
  `disclosure_text`, whatever the worker sent.
- Shared migration 0384 adds `execution_suspended` to the allowed values of
  `elitea_runtime.execution_jobs.cancel_reason`. A new suspension's cancel of
  its in-flight runs records it; an agent's retirement does not. An agent
  run cancelled this way ends with the replay event `execution.failed`,
  code `EXECUTION_SUSPENDED`, the text "An administrator stopped this run.
  The task may be incomplete." and
  `response_metadata.blocked_notice: {"kind": "suspended", "reported": <bool>}`.
  Its response is marked as that error. The stored state stays `CANCELLED`.

**Who is affected.** A client or integration that treats a rejected tool
call as a successful end, or that reads a suspended run as a plain cancel.
The migration replaces one CHECK constraint of `execution_jobs`, which scans
the table once under its lock.

**What to do.** Nothing. Run the migration Job as for every release.
