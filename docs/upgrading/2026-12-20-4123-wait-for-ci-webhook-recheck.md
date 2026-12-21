# Runs: an optional webhook re-check for waits for CI (#4123, ADR-0045 Amendment 1)

**What changed.** Where GitHub can reach Elitea, a signed webhook can shorten
the wait between CI finishing and the next scheduled check. A pipeline trigger
has a new target, `external_condition_recheck`, for GitHub `check_suite`,
`check_run`, `workflow_run` and `status` events. It only moves the next check of
the waiting runs of that repository and commit, in the trigger's own project, to
now, at most once per 30 seconds for each commit. It never continues a run, never
writes check state and starts no run: the outbound check decides. Nothing
depends on it.

- **Off by default.** The platform setting **Waits for CI: Webhook Re-check**
  (`approvals.external_wait_webhook_recheck`, added in #4121 and until now
  unread) turns it on. Off, the events are accepted (`204`) and ignored.
- **GitHub HMAC only.** A trigger of this target is created with
  `{"type": "github", "target_kind": "external_condition_recheck"}`. A bearer
  trigger, a custom signature header or a GitLab trigger is refused with `400`.
  `events` may name any of the four events (default: all four).
- **Replays and floods.** A repeated signed delivery is answered and does
  nothing a second time (the same delivery log every signing trigger uses). A
  trigger takes at most 120 deliveries a minute on each replica; more is `429`
  with `Retry-After`.
- **Tenant migration 0263** (numbered at merge) widens
  `pipeline_triggers.target_kind` from `varchar(16)` to `varchar(32)` and admits
  the new target. It rewrites no row. Shared migration 0398 (see the #4122 note)
  holds the 30-second timestamp.

**Who is affected.** Operators whose Elitea is reachable from GitHub and who want
runs to continue sooner. No one else sees a change.

**What to do.** Nothing, to keep today's behaviour. To use it, turn the setting
on, create the trigger and add the webhook in the GitHub repository as in
[Make a wait for CI end sooner](/how-tos/credentials-toolkits/webhooks-and-triggers#make-a-wait-for-ci-end-sooner).
