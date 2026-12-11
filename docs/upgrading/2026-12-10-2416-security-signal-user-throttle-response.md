# Security signal responses: user throttle and approval escalation (#2416, #2676, ADR-0058 E5.14a/b)

**What changes.**

- A detection rule override can bind responses in a new `responses`
  object: `throttle_user` (writes a user-scoped rate limit entry under LLM
  Governance, named `security-signal-response-<id>`) and `require_approval`
  (adds `write`, `delete`, `external_send`, `payment` and `code_execution`
  to the approval policy of the person's runs admitted while it is active).
  Defaults are 1 hour and 5 requests a minute. The bounds are 60 seconds to
  1 day and 1 to 60 requests a minute.
- A response starts only for the person a derived signal names as its
  subject (never `affected`), only when the rule's threshold is met by
  server-origin signals, only for a person who resolves, and only for a
  derived signal at most 10 minutes old when it is evaluated (a backlog
  after an outage starts nothing). It ends at its expiry, when the rule no
  longer binds it, when the person is erased, or when an operator ends it.
- A rule change that binds, unbinds or re-bounds responses names them in
  its `config.changed` audit event (reason `responses:<kinds>` or
  `responses:none`).
- New review action `throttle_user` on
  `POST /api/v2/admin/security_signals/{signal_id}/actions/throttle_user`
  (needs `security.signals.review` and `llm.policy.manage`). New routes are
  `GET /api/v2/admin/security_signal_responses` and
  `POST /api/v2/admin/security_signal_responses/{response_id}:end` (both
  need `security.signals.review`). The client contract is now 1.107.
  `RuleOverride.responses` and `Review.response_id` are new required response
  fields.
- New signal type `resource.user_restricted` (taxonomy 1.20.0) and security
  audit event type `ai.elitea.security.v1.user.restriction`.
- New elitea-main metrics: `elitea_security_signal_responses_started_total`,
  `elitea_security_signal_responses_ended_total`,
  `elitea_security_signal_response_evaluations_total`,
  `elitea_security_signal_response_end_failures_total`,
  `elitea_security_signal_response_signals_dropped_total` and the gauge
  `elitea_security_signal_responses_overdue`.

**Database.** Shared migration 0379 adds
`elitea_runtime.security_signal_responses`, its evaluation journal and
cursor. It adds `server_origin` to `security_signal_counters`, adds
`server_member_count` and `threshold` to `security_signal_rule_fires`, and
adds `response_id` and the `throttle_user` action to
`security_signal_reviews`. It is additive and needs no downtime. Rule fires
recorded before the upgrade carry no server count, so a derived signal
written by an older replica during a rolling upgrade starts no response.

**Who is affected.** Nobody until an administrator binds a response:
responses are off by default, and a run's approval policy is byte-for-byte
unchanged when no escalation is active. No worker or proto change is needed.

**What to do.**

- Nothing to start with. To use responses, set `responses` on a rule
  override (`PUT /api/v2/admin/security_signal_rules/{rule_id}`).
- Alert on `elitea_security_signal_responses_overdue` above zero: a
  response past its expiry is still in force.
- A throttle needs the gateway's `gateway.governance_config` table in the
  same database, as for every user throttle.
