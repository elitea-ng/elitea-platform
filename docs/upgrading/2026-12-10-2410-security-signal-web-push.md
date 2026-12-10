# Web push for the security signal notification routes (#2410, ADR-0058)

**What changes.**

- Shared migration 0373 recreates the web push outbox trigger
  `web_push_enqueue` on `centry.notifications` (shared 0223) so that it
  also queues `security_signal` notifications, beside `run_finished` and
  `agent_approval_required`. The trigger function and the outbox tables
  are unchanged.
- The web push dispatcher of elitea-main now pushes a security signal
  notification to the recipient's subscribed browsers when the
  notification's route lists the `web_push` channel. The push carries
  exactly a fixed title chosen from the severity, the severity and a link
  to the recipient's notifications page; urgency is high for `high` and
  `critical`. A route without `web_push`, and the hour's "more signals"
  notice, push nothing.
- The web app's push service worker shows the security signal title and
  opens the notifications page. It shows only the fixed titles and opens
  only that page.

**Rolling upgrade.** The trigger is replaced in one statement inside the
migration's transaction; it fires on new rows only, so nothing old is
pushed. A replica of the previous release fans out a queued
`security_signal` row with its own payload builder, which does not know the
type and sends nothing for it, so a push can be missed during the rollout,
never shown twice or with content. The bell and e-mail are unaffected.

**Action.** None. The default route does not list `web_push`. Web push
must be turned on for the deployment and in each recipient's browser.
