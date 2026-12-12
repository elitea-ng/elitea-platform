# Audit export: a refused credential pauses a sink, and dead letters can be re-driven (#2572)

**What changes.**

- A receiver answer 401 or 403, a gRPC `Unauthenticated` or
  `PermissionDenied`, a syslog receiver that refuses the client
  certificate, and a refused token request now pause the export sink. A
  token endpoint that is down does not. Under TLS 1.3, a syslog sink whose
  receiver asks for a client certificate waits up to 250 ms on each new
  connection for the receiver's answer before it writes. Before, they were transient failures with no state. The events wait
  and are never dead-lettered, as before.
- The first refusal after a success raises one `platform.export_degraded`
  signal with the label `reason:credential_refused`. The first success ends
  the pause, and so does any other failure: a receiver that accepts the
  credential and then answers 503 shows the sink as failing, not paused.
- Security signal taxonomy 1.21.0: the labels `sink:` and `reason:` are now
  in the dedup key of `platform.export_degraded`. Two sinks that pause or
  lose evidence in one minute are two ledger rows and two notifications,
  each naming its sink. Before, the second one folded into the first one's
  row. A window that is open at the upgrade keeps the key it had. It closes
  when its minute ends, as before. During that minute, a new signal for the
  same sink opens a new row. Nothing else changes for the rows that exist.
- A failing sink waits between offers: 5 seconds, doubling to a cap of 5
  minutes, from the time the receiver answers. The new sink option
  `max_backoff` (a duration from `5s` to `1h`) sets the cap. Every sink type
  accepts it. A content refusal (400, 413, 422) does not start the wait.
- Shared migration 0386 adds the health columns to
  `elitea_runtime.audit_export_sinks` (`health`, `paused_reason`,
  `paused_since`, `last_error_class`, `last_error_at`, `last_success_at`)
  and `redrive_requested_at` to `elitea_runtime.audit_export_dead_letters`,
  with two indexes. The migration is additive.
- The sink read shows the health and the dead-letter counts. The new route
  `POST /api/v2/admin/audit_export/sinks/{sink_id}/dead_letters/redrive`
  sends dead letters again. It needs `security.export.manage` and is
  refused under a break-glass elevation. It marks only the dead letters of
  the streams that this export relays, and counts the others in
  `unserved`. It refuses a disabled sink with HTTP 409
  (`redrive_sink_disabled`).
- No `client` operation changes; the generated clients change only in
  their contract header.

**Who is affected.** Deployments that export audit events to a SIEM.

**What to do.** Nothing. If an alert routes on `platform.export_degraded`,
it now also fires when a receiver refuses the export credential: rotate the
credential (see "Rotate an export receiver credential" in the operations
guide). A SIEM rule that counts `platform.export_degraded` rows can see one
row for each sink, where it saw one row before. A consumer that reads
`signal.taxonomy_version` sees `1.21.0`. A sink option `max_backoff` with a value out of bounds is refused
at start; do not set one until you have upgraded.

**Rollback.** An older release ignores the new columns and the mark. A
paused sink is delivered as before when the receiver accepts the
credential. An older release refuses a sinks file entry with
`options.max_backoff`: remove it before you roll back.
