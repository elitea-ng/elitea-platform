# Main: a secret for an agent's plan is entered in the console (#3824, ADR-0064)

**What changed.** A plan step that needs a secret has a slot. The person of the plan
fills it at `/admin/app/plans/<plan id>/slots/<step>`, served by
`GET`, `PUT` and `DELETE /api/v2/admin/plans/{planID}/slots/{step}`. The value waits
encrypted for that plan, and the agent sees a fingerprint only. No tool of this release
makes a plan that needs a secret; the first ones come with the provider and mail tools.

**Migration.** Shared `0417` adds the tables `elitea_auth.admin_plan_slots` and
`elitea_auth.admin_plan_slot_events`, and the function
`elitea_auth.admin_plan_slot_event()`. It is additive and locks nothing in use.

**Needs your attention.**

- **A vault master key is needed.** Without one, a plan that needs a secret is refused
  with `admin_mcp.slots_unavailable`. Every other plan works as before.
- **Vault key rotation** seals the waiting secrets again with the other tables. The
  procedure is the same.
- **A new routine**, `main.agent_plan_housekeeping`, is on the Schedules page and runs
  every minute. It closes plans that ran out of time and writes the audit rows of the
  secrets that were deleted with them. An event leaves its waiting table only together
  with its stored audit row; a routine that reports an error here means that rows wait.
- **Turning *Allow plans* off** does not delete the waiting secrets. They go when the plan
  expires (30 minutes), or when the person deletes the secret or discards the plan, which
  stays possible. Turning *Enable agentic administration* off deletes all of them.
- **The signal** `access.agent_admin_refused` has the new reason
  `credentials_via_form`: an agent sent something that looks like a key. If the secret
  is real, replace it.
