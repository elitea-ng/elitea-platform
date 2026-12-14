# Security signals: live feed subject on NATS, and lag and backlog per export sink (#2414, #3634, ADR-0058)

**What changes.**

- elitea-main publishes each security signal, after it commits, on the core
  NATS subject `elitea.events.security.signals` in the MAIN account (ids and
  enums only: signal id, project id, type, severity), and every replica
  subscribes to it once to serve `GET /api/v2/admin/security_signals/stream`.
  The chart grants the `elitea-main` identity publish and subscribe on that
  subject. Nothing else may publish or read it.
- `GET /api/v2/admin/audit_export/sinks` and `GET .../sinks/{sink_id}` return
  `backlog`, `lag_seconds` and `backlog_streams` per sink, computed at read
  time from the sink's stream positions (one indexed probe per position).

**Who is affected.**

- Installs that render the NATS server configuration from the chart: nothing
  to do; the new grant ships with the chart.
- Installs that manage their own NATS accounts or permissions for
  elitea-main: add `elitea.events.security.signals` to the `elitea-main`
  user's publish and subscribe allow lists. Without it, the stream opens but
  carries no frame, and the Signals tab falls back to refreshing every two
  minutes.
- Installs without the live-update plane (no NATS): the stream route answers
  503 and the tab refreshes on its timer; nothing else changes.

**Rollback.** Remove the grant after rolling elitea-main back; an older
elitea-main neither publishes nor reads the subject.
