# Notifications can name no project, and their timestamps carry a zone (#2485, ADR-0058 E11.5a)

**What changes.**

- Shared migration `0316` drops `NOT NULL` from `centry.notifications.project_id`.
  A notification with no project is a platform notification: it is about the
  person, not a project (a personal access token about to expire, a security
  signal for a central auditor who belongs to no project). The personal access
  token expiry notice is now written with no project; before, it took the
  person's first project, or 0.
- The same migration converts `created_at` and `updated_at` from
  `timestamp without time zone` to `timestamptz`. The stored values were UTC,
  and the conversion reads them as UTC, so every row keeps its instant whatever
  the session time zone. `created_at` now defaults to `clock_timestamp()`.
  Every writer stores `now()`.
- Client contract 1.73 (additive): `project_id` stays a required integer and
  is 0 for a platform notification; a new `scope` field (`platform` or
  `project`) says which. A client before 1.73 keeps working. A row an older
  release wrote with project 0 reads as a platform notification.

**Who is affected.** Every install. The type change rewrites
`centry.notifications` under an `ACCESS EXCLUSIVE` lock: on a large table
(millions of rows) the migration takes noticeably longer and notification
reads and writes wait for it. During a rolling upgrade, replicas of the
previous release write zone-less UTC values, which the new column reads in
the database session's time zone (UTC by default): on a database set to
another zone, those rows are off by the offset. A replica of the previous
release cannot read a platform notification, so a person with an expiring
token may see their notification list fail on an old replica until the
rollout ends.

**What to do.** On a large notifications table, run the upgrade in a quiet
period, or prune old notifications first. A report that reads
`centry.notifications` directly and filters on `project_id = <n>` does not see
platform notifications; add `OR project_id IS NULL` where it should.
