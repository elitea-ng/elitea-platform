---
date: 2026-12-13
---
## Project export sinks

**A project can send its own events to its own SIEM.** When the platform administrator allows it (Security Signals: **Allow Project Export Sinks**, off by default), a project administrator can add a webhook sink under `/api/v2/projects/{project_id}/audit_export/sinks`. The sink receives only that project's events: its admin audit rows, run steps, security signals and security audit events. The export applies this scope on every batch, so the sink never receives another project's events, platform events, or the global admin audit chain's checkpoint. Two platform ceilings cap it: a project sink is `pseudonymous` and sends `metadata` unless the platform raises them. Every change raises `platform.sink_changed` or `platform.control_disabled` in the platform partition, naming the project. See [Project export sinks](/console/audit-trail#project-export-sinks).
