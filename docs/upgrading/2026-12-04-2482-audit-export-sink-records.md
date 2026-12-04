# elitea-main: audit export sinks become records, the export cursor is keyed by sink record (#2482, ADR-0058)

**What changes.**

- Shared migration 0305 creates `elitea_runtime.audit_export_sinks`, one
  record per export sink, and re-keys `elitea_runtime.audit_export_cursors`
  by `(stream, sink_id, partition_key)`. `sink_id` is a foreign key to the
  sink record with `ON DELETE CASCADE`. The free-text `sink` column of the
  cursor table is dropped.
- **Every existing export position is carried over unchanged.** Nothing is
  exported again after the upgrade, and nothing is skipped.
- The two environment sinks (`otlp`, `webhook`) get a record from their
  existing positions. On an install that never exported, elitea-main creates
  the records when the export starts.
- Each seeded record stores `seeded_fresh`. It is true only when the
  migration found a fresh install. Fresh means every account was the
  untouched bootstrap seed account (id 1, `dev@elitea.ai`, never signed in,
  no identity-provider link), or there was no account. The one definition is
  the SQL function `elitea_runtime.is_fresh_install()`. On a database whose account table lacks a column (`last_login`, the provider links), that test is left out. Without an `email` column only an empty table counts as fresh. The migration
  records its answer once, in `elitea_runtime.audit_export_install`. A later
  release reads `seeded_fresh` for the default of a sink's security signal
  switch: on for a fresh install, off for an upgrade.
- A dead-letter sink name with no position gets a **disabled** record. This
  covers a sink removed before the upgrade and the label `decode` (security
  audit records that could not be decoded, type `internal`). Every row of
  `elitea_runtime.audit_export_dead_letters` therefore names a sink record.
  The one exception is a row whose sink is not a valid sink name. Only a
  hand edit can write one. Such rows keep no record, and the migration logs
  a NOTICE with their count.
  Later stories decide when these disabled records go: dead-letter
  retention (#2483) and dead-letter re-drive (#2572).
- **Changed behaviour when you remove a sink from the configuration.** The
  relay used to delete only that sink's positions. Now:
  - If no dead letter names the sink, the relay deletes its record, and the
    positions go with it.
  - If dead letters name it, the relay keeps the record, disabled, and
    deletes its positions. The dead letters stay as evidence.
  - Either way, the removed sink no longer holds retention back.
  - If you configure the sink again, its record is enabled again and it
    starts at the newest row. History is not replayed.

**Who is affected.** Every install runs the migration. What the export
sends, and when, does not change.

During a rolling upgrade, a replica of the previous release fails its export
pass while it runs, because its statements name the dropped column. It
retries on the next tick. The step record retention of the previous release
deletes nothing while its statement fails. No event is lost: positions only
move after delivery. The scheduler's audit trail sweep works with either
release.

**What to do.** Nothing for the upgrade.

If you switched the audit export off and the scheduler warns that it is
holding expired rows for an export position, retire the export's sink
records the way the relay does. First delete the records no dead letter
names: `DELETE FROM elitea_runtime.audit_export_sinks k WHERE k.origin =
'operator' AND NOT EXISTS (SELECT 1 FROM
elitea_runtime.audit_export_dead_letters d WHERE d.sink = k.name)`. Then
release the positions of the records that remain: `DELETE FROM
elitea_runtime.audit_export_cursors`. This replaces the old hint that deleted
cursor rows. See the admin guide, *Audit trail*, section *Retention never
outruns the export*, and *Audit evidence and retention*, section *Export
sinks and their positions*.
