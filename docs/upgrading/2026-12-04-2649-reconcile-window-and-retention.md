# Security signals: the reconcile window and the request-log retention (#2649, ADR-0058)

**What changes.**

- elitea-main now refuses (HTTP 400) a `gateway_request_log` retention
  maximum shorter than the security signal stream's `max_age` (the
  reconcile window, `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE`: the shorter of 7
  days and `natsBootstrap.securitySignals.retentionDays`). The message names
  the stream `GATEWAY_SECURITY_SIGNALS` and says to lower
  `natsBootstrap.securitySignals.retentionDays` first. The guardrail
  verdicts follow the same class.
- A window shorter than 7 days raises `platform.control_disabled` with the
  change kind `reconcile_window_shortened` once per window value, and
  elitea-main holds the posture entry "reconcile window shortened to N days
  by the retention setting" and logs it when the reconcile routine starts.
  Nothing refuses to start: the gateway and elitea-main start whatever the
  window is.
- A policy stored shorter than the window before this upgrade is kept (it
  can be saved again with the same or a longer maximum);
  elitea-main logs a warning with the posture entry
  `reconcile_window_exceeds_retention`.

**Who is affected.** Installs that keep the request log for fewer than 7
days. No migration, no new Helm key, no API shape change.

**What to do.** If you keep the request log for fewer than 7 days, set
`natsBootstrap.securitySignals.retentionDays` to the same number of days and
upgrade, before (or instead of) saving a shorter retention: the effective
window is printed by the NATS bootstrap Job on every upgrade.
