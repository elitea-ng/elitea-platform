# API: security signal read routes (#2404, ADR-0058)

**What changed.** Four new read-only routes serve the security signal ledger:
`GET /api/v2/admin/security_signals[/{signal_id}]`, gated on `security.signals.view`
in the administration mode, and
`GET /api/v2/elitea_core/security_signals/prompt_lib/{project_id}[/{signal_id}]`,
gated on `security.signals.project.view` in the project. The client contract is now
1.87: the two detail operations are `client` operations.

**Who is affected.** Holders of those permissions (shared 0327) can now read signals.
Nothing else changes. There is no migration, and no existing route changes.

**What to do.** Nothing. To keep a project admin from reading their project's
signals, remove `security.signals.project.view` from that project's admin role.
