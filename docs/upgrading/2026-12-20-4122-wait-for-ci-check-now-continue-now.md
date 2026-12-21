# Runs: Check now and Continue now on a wait for CI (#4122, ADR-0045 Amendment 1)

**What changed.** A run that waits for CI now shows a waiting card with the pull
request, the time of the last check and how many checks are still running, and
two buttons beside **Stop**:

- **Check now** polls GitHub at once for the wait (once a minute for each wait;
  a second press inside the minute is answered `429` with `Retry-After`). It is
  open to a user participant of the conversation.
- **Continue now** continues the run before CI finishes, with the checks as
  last seen and the unfinished ones marked `pending`
  (`status: resumed_early`, `resumed_by: person`). It is open to the people who
  may answer the run's cards: the conversation's author or the question's
  author. A project administrator outside the conversation can use neither.

Three new routes serve the card, beside the interrupt ledger's: the list of a
response's open waits, and `POST .../external-waits/{wait_id}/check` and
`.../continue`. A project event `agent_external_wait_updated` carries the counts
after each poll. When a run continues, the response's `meta.external_wait_resumes`
holds one entry for the line the transcript shows. Both actions are audited:
`run.external_wait.check_requested` and `run.external_wait.resumed` with
`resumed_by: person`.

- **Shared migration 0398** (numbered at merge): two timestamps,
  `external_waits.check_requested_at` and
  `external_condition_targets.recheck_requested_at`, the compare-and-set of the
  one-a-minute and the one-per-30-seconds limits. No backfill, no permission.
- **No new setting, environment variable or permission.** Check now and
  Continue now use the permissions the run's cards already use
  (`models.applications.task.get` and `models.chat.messages.create`).

**Who is affected.** Every deployment that runs the agent runtime. Nothing
changes for a run that does not wait for CI.

**What to do.** Nothing, apart from the rollout order of #4120: upgrade the
workers before the main service. A **Continue now** does not count against the
task's maximum continuations, and the run's caps, spend and deadline carry over.
It goes through the same resume checks as an automatic resume, so a suspension
still ends the wait.
