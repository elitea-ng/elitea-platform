# elitea-main: drain of the gateway's security signal stream (#2349, ADR-0058)

**What changes.**

- Each elitea-main replica with the live-update NATS connection
  (`ELITEA_EVENTS_NATS_URL`) drains `GATEWAY_SECURITY_SIGNALS` through the
  durable consumer `security-signal-ingest`, over its service imports. It
  verifies each message's signature before reading it, stores each batch
  in one transaction, and confirms a message only after the commit. A
  signal published while elitea-main was down is stored once when it
  starts.
- A message that can never be stored (bad signature, unreadable body,
  event time older than the stream's `max_age` plus 5 minutes or more than
  5 minutes ahead, refused by the signal registry, a row the database
  refuses for its data) is removed from the stream and counted; the rest
  of its batch is still stored. A database failure delivers it again after 5 s,
  doubling to 60 s.
- With no gateway public key, no deployment HMAC key, or severity
  overrides that could not be read, the drain pauses and checks again every
  30 seconds. The signals wait in the stream; nothing is dropped.
- elitea-main now reads `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE` (the chart
  already sets it from `natsBootstrap.securitySignals.retentionDays`).
  Unset or not a duration means 7 days.
- New metric: `elitea_security_signal_drain_total{result,reason}`. The
  signature metrics of #2344
  (`elitea_security_signal_signature_refused_total`,
  `elitea_security_signal_signature_verified_total`) now appear.

**Who is affected.** Installs with NATS. elitea-main without
`ELITEA_EVENTS_NATS_URL` starts and serves as before and logs that the
drain did not start. With NATS but before the bootstrap Job created the
consumer, it serves and attaches once the consumer exists. Until a later
release declares the gateway's detectors, a gateway signal that names a
detector is terminated with the reason `rejected:detector`: expected, not a
fault.

**What to do.** Nothing. Keep `natsBootstrap.securitySignals.retentionDays`
equal to the retention policy, as before. If signals do not arrive, see the
deployment guide, *Operations*, section *Security signals do not arrive*.
