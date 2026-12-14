# Client telemetry: the Client health card (#2704)

**What changes.**

- elitea-main serves `GET /api/v2/admin/security_signals/client_health`. It
  needs the central permission `security.signals.view` in the administration
  mode, as the other security signal reads do. Shared migration 0327 already
  grants it to `super_admin`, `admin` and `security_auditor`; no new
  permission and no migration.
- The route answers aggregates over the client telemetry recent window
  (`elitea_runtime.client_telemetry_recent`, shared 0347): reports per client
  kind with its policy, per platform and app version, per hour over the last
  24 hours, the top 10 error classes with their route template and the
  support reference of their newest report, up to 20 platform and app
  version groups, the number of reporting people,
  and the oldest and newest report. It answers no user id, email or message
  text. It answers 503 without a database or when the window cannot be
  read; elitea-main logs the cause.
- The admin console's Security signals Overview shows the **Client health**
  card from it. The console asks the route only for a caller whose console
  document opens the Security signals item.
- No `client` operation changes; there is no client-contract bump.

**Who is affected.** Administrators who read the Security signals console.

**What to do.** Nothing.

**Rollback.** An older release does not serve the route and shows no card;
nothing is stored.
