# Audit export: a refused credential pauses a sink, and dead letters can be re-driven (#2572)

**What changes.**

- A receiver answer 401 or 403, a gRPC `Unauthenticated` or
  `PermissionDenied`, and a refused token request now pause the export
  sink. Before, they were transient failures with no state. The events wait
  and are never dead-lettered, as before.
- The first refusal after a success raises one `platform.export_degraded`
  signal with the label `reason:credential_refused`. The first success ends
  the pause.
- A failing sink waits between offers: 5 seconds, doubling to a cap of 5
  minutes. The new sink option `max_backoff` (a duration from `5s` to
  `1h`) sets the cap. Every sink type accepts it.
- Shared migration 0386 adds the health columns to
  `elitea_runtime.audit_export_sinks` (`health`, `paused_reason`,
  `paused_since`, `last_error_class`, `last_error_at`, `last_success_at`)
  and `redrive_requested_at` to `elitea_runtime.audit_export_dead_letters`,
  with two indexes. The migration is additive.
- The sink read shows the health and the dead-letter counts. The new route
  `POST /api/v2/admin/audit_export/sinks/{sink_id}/dead_letters/redrive`
  sends dead letters again. It needs `security.export.manage` and is
  refused under a break-glass elevation.
- No `client` operation changes; the generated clients change only in
  their contract header.

**Who is affected.** Deployments that export audit events to a SIEM.

**What to do.** Nothing. If an alert routes on `platform.export_degraded`,
it now also fires when a receiver refuses the export credential: rotate the
credential (see "Rotate an export receiver credential" in the operations
guide). A sink option `max_backoff` with a value out of bounds is refused
at start; do not set one until you have upgraded.

**Rollback.** An older release ignores the new columns and the mark. A
paused sink is delivered as before when the receiver accepts the
credential. An older release refuses a sinks file entry with
`options.max_backoff`: remove it before you roll back.
