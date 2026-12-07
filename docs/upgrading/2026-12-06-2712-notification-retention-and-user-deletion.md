# Notifications: age retention and deletion on user deletion (#2712, ADR-0058)

**What changes.**

- Shared migration 0325 adds two functions, `centry.notification_held` and
  `centry.notification_user_held` (legal hold tests), and two partial indexes
  on `centry.notifications`: seen rows by `created_at`, and rows whose `meta`
  names a `sender_user_id`. No table and no column change.
- elitea-scheduler has a new hourly routine, `scheduler.notification_retention`,
  configured by the new `NOTIFICATION_RETENTION_DAYS` (chart
  `scheduler.env.NOTIFICATION_RETENTION_DAYS`, compose `elitea-scheduler`
  environment). **Default 90: the first pass after the upgrade deletes every
  seen notification older than 90 days** that no legal hold covers. Unseen
  notifications are kept however old, except those of accounts that no
  longer exist (next point). Set `"0"` to keep seen notifications forever;
  `"0"` does not stop the deletion of notifications of accounts that no
  longer exist. A negative value is treated as unset (90). The routine
  pauses in maintenance mode, like the other sweeps.
- Deleting a user account now deletes that person's notifications (seen or
  not) in the delete's transaction, and removes `sender_user_id` and `sender`
  from other people's notifications that name the person (chat mentions). The
  same routine finishes this after an upgrade for accounts deleted earlier.
  **On its first pass after the upgrade it deletes every notification, seen
  or unseen and whatever its age, addressed to a positive user id that has
  no row in `auth_core__user`**, including those of accounts deleted before
  this release, and removes such ids as a sender. This does not depend on
  `NOTIFICATION_RETENTION_DAYS`. A row whose user id is NULL, 0 or negative
  names no person and is never deleted this way.
- A legal hold keeps what it covers: a `project` hold the notifications of its
  project, a `user` hold the notifications of its person and that person's
  name as a sender. When the hold is released, the routine's next pass
  deletes (or unnames) them under the rules above.
- Every deletion writes a sync tombstone, so clients drop the rows; nothing
  changes in the API.

**What to do.**

- Decide the window before you upgrade. To keep seen notifications
  forever, set `scheduler.env.NOTIFICATION_RETENTION_DAYS: "0"`.
- Before you upgrade, check for notifications addressed to accounts that no
  longer exist: `SELECT count(*) FROM centry.notifications n WHERE n.user_id
  > 0 AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id =
  n.user_id)`. The first pass deletes them unless a legal hold covers them;
  place a hold first if any must be kept.
- The index builds take a SHARE lock on `centry.notifications` for as long as
  they run: notification writes (and the requests that write them, such as a
  moderation decision) wait. On a large table, run the upgrade in a quiet
  period.

**Rolling upgrade.** A new scheduler that runs before elitea-main has applied
0325 finds no hold functions and skips its pass (logged), so nothing is
deleted without the hold check. An old elitea-main replica keeps writing
notifications as before.
