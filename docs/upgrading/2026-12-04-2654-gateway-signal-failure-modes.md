# The gateway queues detections and volume signals apart (#2654, ADR-0058)

**What changes.**

- The gateway's security signal publisher keeps one in-memory queue per
  stream instead of one shared queue: 4 096 signals for the signal stream
  (detections, `content.*`, `egress.*`) and 4 096 for the volume stream
  (`resource.*`, `access.authn_*`). Before, a flood of rate-limit refusals
  could fill the shared queue and drop a blocked request's detection, which
  then waited for reconcile. Now a flood fills only the volume queue.
- The publishing workers take the signal stream's queue first; after 16
  detections in a row they publish one waiting volume signal, so the volume
  stream is never starved.
- **Memory:** a signal is about 1 KB encoded, so the bound per gateway
  replica rises from about 4 MB to about 8 MB when both queues are full.
- No metric or label changes: a full queue still counts on
  `gateway_security_signal_dropped_total`, and a failed publish on
  `gateway_security_signal_publish_failed_total{type,stream}`.

**Who is affected.** Every install with the gateway's security signals on.
Size the gateway's memory limit with the extra 4 MB per replica in mind.

**What to do.** Nothing is required: no environment variable, Helm key or
schema changes. See *When a security-signal delivery path fails* in the
operations guide.
