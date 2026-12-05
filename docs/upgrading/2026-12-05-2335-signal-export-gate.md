# Audit export: security signal stream behind a gate (#2335, ADR-0058)

**What changes.**

- The SIEM audit export can send the security signal ledger as a fourth
  stream, `security_signal`, in the `elitea.audit.v1` envelope. It is behind
  the new elitea-main variable `ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED`,
  default `false`. While it is `false` no signal relay starts, no signal
  leaves on any sink and no signal stream position is created: the export
  behaves exactly as before.
- With it `true`, each chain partition (the platform partition and one per
  project) has its own position per sink, events go in chain order inside a
  partition, partitions are served in turn, and each event takes the sink's
  next `delivery_seq`. A person actor is exported as the user id, or as
  `unknown` once erased or pending erasure. The clear client address the
  ledger keeps for some access signals is not exported.
- OTLP records of a signal take their severity from the signal severity
  (`info` INFO, `low` WARN, `medium` ERROR, `high` ERROR3, `critical`
  FATAL) and carry `elitea.signal.type`, `.severity`, `.category` and
  `.partition`.
- Shared migration 0311 adds the dead-letter class of the new stream: its
  dead letters follow the `security_signal` retention class.

**Who is affected.** No one until the variable is set. The chart value that
sets it (`main.securitySignals.exportEnabled`) comes with a later release;
until then set `main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED` yourself.

**What to do.** Nothing to keep today's behaviour. To try the stream, set the
variable to `true` on a deployment whose SIEM may receive user ids, and
filter on `source = security_signal`. If you set it back to `false`, delete
the stream's positions so the retention sweeps do not count them as losses:
`DELETE FROM elitea_runtime.audit_export_cursors WHERE stream = 'security_signal'`.
See `apps/elitea-docs/src/content/docs/reference/audit-event-schema.mdx`
("Signals on the export").
