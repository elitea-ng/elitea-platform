# Security signals: reference content level and project excerpt switch (#2429, #2430, ADR-0058)

**What changes.**

- `content_level_ceiling` (chart `main.securitySignals.contentLevelCeiling`)
  is now applied. A sink gets the lower of the ceiling and its own
  `contentLevel`.
- A sink can now be set to `contentLevel: reference`. Each signal on it then
  carries a signed reference token in `signal.evidence.ref`. The token is
  valid for 7 days. If the signal has no step content, it carries a
  `content_unavailable:` label instead. On every sink, a reference that a
  producer set is dropped.
- `excerpt` is still refused for a sink. A later release builds the excerpt.
- Shared migration 0383 adds
  `elitea_runtime.security_signal_project_content`, the per-project excerpt
  switch. The switch is off by default. A project admin sets it in Settings,
  General. Turning it on raises `platform.sink_changed` with
  `change:excerpt_enabled`.

**Who is affected.** Nobody needs to act. Existing sinks stay at
`metadata`, and the ceiling default stays `metadata`, so the bytes sent to
each sink do not change. A receiver that wants reference tokens sets both
the ceiling and the sink's `contentLevel` to `reference`.

**What to do.** Nothing on upgrade. The migration runs at start-up.
