# Blocked notices from elitea-main: guardrail notices route and run failure events (#2679)

**What changes.**

- `GET /api/v2/elitea_core/guardrail_notices/prompt_lib/{project_id}/{run_id}`
  gains `blocked_notices` (at most 16) and a `blocked_notice` on each
  `blocked` and `unavailable` notice. The existing fields are unchanged.
- The `execution.failed` event of a run that failed with a rate limit, a
  budget, a run cap or a refused access gains
  `response_metadata.blocked_notice` (`kind` and `reported`). The existing
  fields are unchanged.
- The `security_signals` configuration section gains the boolean key
  `notice_show_control_name` (default `false`).
- The chart gains `main.securitySignals.noticeShowControlName` (default
  `false`), rendered as `ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME`.
  It is the value used until an administrator saves the key. Like the other
  `main.securitySignals` keys, the variable is chart-owned: setting it in
  `main.env` fails the render.

**Who is affected.** Nobody has to act. There is no migration. Clients that
predate client contract 1.72 ignore the new fields.

**What to check.** If the guardrail entry names in your organisation should
be shown to the people who are blocked, set `notice_show_control_name` to
`true` in the **Security Signals** section of the Configuration page or set
`main.securitySignals.noticeShowControlName: true`. A notice says that the
refusal was reported exactly when the sign-in security notice
(`disclosure_text`) is not empty; empty it if your organisation does not
report refusals.
