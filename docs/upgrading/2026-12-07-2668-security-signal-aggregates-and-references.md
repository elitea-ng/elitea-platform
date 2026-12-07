# API: security signal aggregates and notice reference lookup (#2668, ADR-0058)

**What changes.**

- New read routes, all behind the existing gates of the signal list
  (`security.signals.view` centrally, the project admin view for a
  project): `GET /api/v2/admin/security_signals/aggregates`,
  `GET /api/v2/elitea_core/security_signals/prompt_lib/{project_id}/aggregates`,
  `GET /api/v2/admin/security_signals/references/{reference}` and
  `GET /api/v2/elitea_core/security_signals/prompt_lib/{project_id}/references/{reference}`.
- The client contract moves to 1.89. No client operation changes.

**Who is affected.** Nobody needs to act. Nothing is migrated for these
routes, and no existing route changes.

**What to do.** Nothing.
