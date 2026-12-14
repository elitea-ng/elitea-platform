# Audit export: sinks catch up security audit events they missed while not served (#3628, ADR-0058)

**What changes.**

- A project sink that was not served while `project_sinks_enabled` was off,
  and an administrator sink that was not served while
  `main.auditExport.administratorSinks.enabled` was off (or a disabled sink
  record), now receives the security audit events it missed once it is
  served again. They come from the durable store
  (`elitea_identity.security_audit_events`), in chain order, before the
  newer events, with no gap in the sink's `delivery_seq`. The documented
  security audit gap of project sinks is closed.
- A sink being caught up is left out of the outbox pass, so it never holds
  the outbox for the other sinks; its catch-up runs on a loop of its own,
  and a failing or slow receiver holds only that sink (a warning is logged
  and the next pass resumes from its positions).
- History older than a sink is never sent: a new security audit position
  starts after the partition's last event written before the sink was
  created.
- New shared migration `0389_security_audit_catchup_start.sql`, data only:
  an existing security audit position still at 0 (it never settled
  anything) moves to that same start, so the catch-up does not send it the
  partition's earlier history. It creates nothing.

**Who is affected.** Installs with audit export sinks. A sink that missed
security audit events since this stream got per-sink positions receives
them after the upgrade, once. A sink that already holds some of them by
another path receives those again with their original `event_id`:
receivers deduplicate on `event_id`, as for every stream.

**What to do.** Run the migrations (`elitea-migrate`) before rolling out
elitea-main. Nothing to configure.
