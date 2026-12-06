# Notifications: age retention and deletion on user deletion (#2712, ADR-0058)

**What changes.**

- Shared migration 0321 adds two functions, `centry.notification_held` and
  `centry.notification_user_held` (legal hold tests), and two partial indexes
  on `centry.notifications`: seen rows by `created_at`, and rows whose `meta`
  names a `sender_user_id`. No table and no column change.
- elitea-scheduler has a new hourly routine, `scheduler.notification_retention`,
  configured by the new `NOTIFICATION_RETENTION_DAYS` (chart
  `scheduler.env.NOTIFICATION_RETENTION_DAYS`, compose `elitea-scheduler`
  environment). **Default 90: the first pass after the upgrade deletes every
  seen notification older than 90 days** that no legal hold covers. Unseen
  notifications are kept however old. Set `"0"` to keep seen notifications
  forever. The routine pauses in maintenance mode, like the other sweeps.
- Deleting a user account now deletes that person's notifications (seen or
  not) in the delete's transaction, and removes `sender_user_id` and `sender`
  from other people's notifications that name the person (chat mentions). The
  same routine finishes this after an upgrade for accounts deleted earlier:
  notifications addressed to a positive user id with no account row are
  deleted on its first pass, including those of accounts deleted before this
  release. A row whose user id is NULL, 0 or negative names no person and is
  never deleted this way.
- A legal hold keeps what it covers: a `project` hold the notifications of its
  project, a `user` hold the notifications of its person and that person's
  name as a sender. They are deleted on the first pass after the release.
- Every deletion writes a sync tombstone, so clients drop the rows; nothing
  changes in the API.

**What to do.**

- Decide the window before you upgrade. To keep today's behaviour (nothing
  deleted by age), set `scheduler.env.NOTIFICATION_RETENTION_DAYS: "0"`.
- The index builds take a SHARE lock on `centry.notifications` for as long as
  they run: notification writes (and the requests that write them, such as a
  moderation decision) wait. On a large table, run the upgrade in a quiet
  period.

**Rolling upgrade.** A new scheduler that runs before elitea-main has applied
0321 finds no hold functions and skips its pass (logged), so nothing is
deleted without the hold check. An old elitea-main replica keeps writing
notifications as before.
