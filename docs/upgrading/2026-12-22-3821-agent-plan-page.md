# Main: the page of an agent's plan (#3821, ADR-0064)

**What changed.** The console has the page `/admin/app/plans/<plan id>`. Main serves
`GET /api/v2/admin/plans/{planID}` and the writes `confirm`, `apply` and `discard`
under it. They take a browser session only and answer 404 to everyone but the person
the plan belongs to. `apply_plan` applies an access-granting or dangerous plan once
that person confirmed it on the page. A critical plan is applied on the page only.

**Migration.** Shared `0415` adds three columns to `elitea_auth.admin_plan_payloads`
and the table `elitea_auth.admin_plan_confirmations`. It is additive and locks briefly.

**Needs your attention.**

- **Nothing changes while *Allow plans* is off**, which is the default.
- **The console link of a plan changed** to `/admin/app/plans/<id>`. A plan lives 30
  minutes, so no stored link needs a change.
- **Two new dangerous actions** ask for a reason: the confirmation (dangerous) and the
  apply (critical, which also asks for a recent sign-in and is refused under an
  elevation).
- **The signal** `access.agent_admin_confirmation_declined` is raised for the first time,
  when a person turns a plan down. `access.agent_admin_refused` has the new reason
  `confirmation_name_mismatch`.
- The audit row of a plan's step now carries the reason.
