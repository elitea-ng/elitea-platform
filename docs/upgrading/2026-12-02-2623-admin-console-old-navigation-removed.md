# Admin console: the old navigation and the injected permission list are gone (#2623, ADR-0059 R4.9)

**What changes.**

- The admin console always shows the six labelled areas. The earlier
  navigation, two unlabelled groups, is removed. Release v7.10.0 kept it for
  one release on an upgraded deployment (#2532).
- The platform setting `admin_console.admin_console_areas` is removed, with
  the **Admin › Features › Administration console** section that edited it.
  Shared migration **0293** deletes the stored row. It does nothing on a
  database without `centry.platform_config`.
- The console capability document, `GET /api/v2/admin/console`, no longer
  carries `admin_console_areas`. It carries a new field, `actions`: the ids of
  the actions the caller's roles hold that are narrower than their item, such
  as `project_delete` on Projects or `legal_hold_manage` on Data retention.
  The console disables a control whose action is not listed, as it did from
  the permission list.
- The page served at `/admin/app` no longer carries the administration
  permissions of the person who opens it. `window.admin_ui_config` keeps the
  API base, the person's id, name and e-mail address, and `access`
  (`granted`, `denied`, `unauthenticated` or `unavailable`). The `permissions`
  and `roles` fields are gone. What the console shows comes only from the
  capability document.
- **Show** on Secrets is enabled for a role that holds
  `configuration.secrets.secret.view`, the permission the reveal route checks.
  It used to look for a listing permission that no built-in role holds, so it
  was disabled for most administrators.
- Configuration no longer mounts an editor for the sections that have their
  own pages: LLM Proxy, Identity providers, Native clients and Microsoft
  apps. Their rows in Configuration link to those pages, as before.

**Who is affected.**

- Administrators of a deployment that still had the setting off. They see
  the six areas after the upgrade. Every page keeps its address.
- Scripts or browser extensions that read `admin_ui_config.permissions` or
  `admin_console_areas`. Read the capability document instead. The server
  still checks every request.

**What to do.** Nothing, unless a script reads one of the removed fields.

**Rollback.** The previous release reads the setting with its code default,
on, so it shows the six areas too. To bring back the old navigation on that
release, turn the setting off again under **Admin › Features**.
