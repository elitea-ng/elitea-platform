# Security signal responses in the admin console (#2677)

**What changes.** The admin console uses the existing response routes:

- a signal's drawer has **Throttle user**
  (`POST /api/v2/admin/security_signals/{signal_id}/actions/throttle_user`),
  with a duration of up to one day and a request ceiling;
- a rule's drawer binds `throttle_user` and `require_approval` through the
  existing rule update;
- a new **Responses** tab at `/admin/app/security/signals/responses` lists
  the active and recent responses with **End now**.

The console capability document (`GET /api/v2/admin/console`) adds the action
`llm_policy_manage`, held with `llm.policy.manage`: the throttle route needs it
beside `security.signals.review`, and the console turns **Throttle user** off
without it. The LLM manager's document now lists this action too.

**Who is affected.** Reviewers with `security.signals.review` and
`llm.policy.manage` (`super_admin` and `admin` by default) can throttle from
a signal. A client that validates the console document against a closed list
of action ids must accept the new one.

**No action needed.** No migration, no new setting, no route change.
