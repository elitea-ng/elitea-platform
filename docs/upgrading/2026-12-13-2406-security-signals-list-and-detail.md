# Security signals list and detail drawer (#2406)

**What changes.**

- The admin console's **Security › Security signals** item gains a
  **Signals** tab at `/admin/app/security/signals/list`. It reads the
  existing `GET /api/v2/admin/security_signals` and
  `GET /api/v2/admin/security_signals/{signal_id}` routes
  (`security.signals.view`). No new route, permission or migration.
- `/admin/app/security/signals/<signal id>` now opens that signal in the
  Signals tab. A security notification in the bell links there instead of to
  the Overview.
- The Audit Trail page reads `trace_id`, `project_id`, `date_from` and
  `date_to` from its address when it opens, so a link can open it filtered.

**What to do.** Nothing. If a proxy or a policy in front of the console
allows only known console paths, allow `/admin/app/security/signals/*`.
