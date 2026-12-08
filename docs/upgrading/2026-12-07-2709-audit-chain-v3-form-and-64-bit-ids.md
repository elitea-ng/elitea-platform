# Audit Trail: chain form v3 without the email, 64-bit ids (#2709, ADR-0058)

**What changes.**

- Shared migration 0336 records the Audit Trail chain form
  `elitea.audit_events.v3` from the chain head's next position (one position
  later when form v2 starts there and has not hashed a row yet, as on a fresh
  or idle install: each position has one cut-over). v3 hashes the
  fields of v2 without `user_email` and without seven columns nothing writes
  (`tool_name`, `model_name`, `input_tokens`, `output_tokens`, `llm_cost`,
  `token_source`, `cost_source`), and adds the new column `actor_label`.
  Every existing row keeps its v1 or v2 hash and still verifies; the chain
  verification route verifies across the change.
- Elitea stops writing `centry.audit_events.user_email`. A person is named by
  `user_id`; a caller that is not a person (a SCIM client,
  `scim:<client name>`, or a token without an owning user, `token:<id>`) is
  named in `actor_label`. The Audit Trail, Access history and the SIEM export
  read `actor_label` and fall back to the stored email on older rows.
- `centry.audit_events.id`, `entity_id` and the id sequence become `bigint`.

**Downtime.** Widening the ids rewrites `centry.audit_events` and its indexes
under an `ACCESS EXCLUSIVE` lock, once. While it runs, audit inserts (and
with them the requests that write an audit row) and the Audit Trail wait.
Plan about 100 MB of rewrite per million rows plus the indexes: seconds on
ordinary storage for the default 365-day window of a typical install. Count
your rows first (`SELECT count(*) FROM centry.audit_events`) and run the
upgrade in a quiet window if the table is large. The rewrite needs free disk
for a second copy of the table.

**Rolling upgrade.** A replica still on the previous release may write an
email for a few seconds after the migration; that row is hashed in v3, so the
email is outside its hash. The migration refreshes the database functions
that read the table, so open connections do not keep stale plans for the
chain trigger. Statements a client prepared before the widening (the audit
insert, the Audit Trail and export reads of a replica still running the
previous release) can fail once per connection with "cached plan must not
change result type" and are re-prepared on the next call; an audit batch
that fails that way on an old replica is lost. From the release that adds
`elitea_audit_rows_dropped_total{reason}` (#3370, see
`2026-12-07-3370-audit-rows-dropped-metric.md`), elitea-main resends such a
batch once and counts any row it still loses on that metric; watch it during
the rollout. Replace the old replicas
promptly after the migration (a normal rolling deploy does), or run the
upgrade in a quiet window. A migration that cannot refresh a function it
does not own logs a WARNING naming it; reconnect the sessions that use it.

**What does not change yet.** The email stored on rows chained in v1 or v2 is
still covered by their hash and cannot be cleared; erasing it is a later
step (#2710). No setting, no chart value and no permission changes.
