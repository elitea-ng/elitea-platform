# Project export sinks (#2400)

**What changes.**

- Three new keys in the Security Signals section of the console, with chart
  values under `main.securitySignals.projectSinks`:

  | Console key | Chart value | Variable | Default |
  |---|---|---|---|
  | `project_sinks_enabled` | `projectSinks.enabled` | `ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED` | `false` |
  | `project_sink_identity_ceiling` | `projectSinks.identityCeiling` | `ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING` | `pseudonymous` |
  | `project_sink_content_ceiling` | `projectSinks.contentCeiling` | `ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING` | `metadata` |

  A saved console value wins over the chart value.
- New routes, gated by `models.project_settings.edit` in the path project:
  `GET|POST /api/v2/projects/{project_id}/audit_export/sinks`,
  `GET|PUT|DELETE /api/v2/projects/{project_id}/audit_export/sinks/{sink_id}`,
  `POST /api/v2/projects/{project_id}/audit_export/sinks/{sink_id}/test` and
  `GET /api/v2/projects/{project_id}/audit_export/settings`.
- The administrator list (`GET /api/v2/admin/audit_export/sinks`) also shows
  project sinks, with origin `project`, the stored name
  `p<project id>_<name>` and the delivery state `project_sinks_disabled`
  while the setting is off.
- An administrator sink can no longer take a name of the form
  `p<digits>_...`. If you have one, rename it before you allow project
  sinks: a change of that sink is still accepted, but a new one with such a
  name is refused with `sink_name_invalid`.
- New detection-weakening kind `project_sinks_disabled`
  (`platform.control_disabled`), raised when `project_sinks_enabled` is
  turned off. New `platform.sink_changed` kinds `project_sinks_enabled`,
  `project_sink_identity_ceiling_raised` and
  `project_sink_content_ceiling_raised`. A project sink's own change signals
  carry the label `project:<id>`.

- While the setting is off, a project sink can still be read, deleted or
  narrowed (disabled, a tighter filter, a lower content level,
  `pseudonymous`, secrets cleared); any other change is refused with
  `project_sinks_disabled`.
- A deleted project's sinks are deleted with their dead letters and a
  `config.changed` event by `system:project_deletion`; while the setting is
  off they go at once, so the scheduler never holds the project's signal
  partition for them.
- The security signal posture reads a project sink only while the setting
  is on, and a project sink alone never clears `no_checkpoint_receiver`.

**Who is affected.** Nobody needs to act: project sinks stay off until you
turn `project_sinks_enabled` on.

**While the setting is off, project sinks miss security audit events.** The
admin audit, run step and security signal streams resume from each project
sink's own position when you turn the setting on again, with nothing lost.
The security audit stream does not: it is sent from its outbox to the sinks
served at the time, so the security audit events written while the setting
was off are not delivered to project sinks, and each one's next security
audit checkpoint shows the jump in the chain sequence. Catching up is
tracked in #3628.

**No migration.** The sink table already holds the origin and the project.
