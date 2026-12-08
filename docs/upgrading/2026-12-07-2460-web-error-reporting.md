# The web application sends error reports (#2460, ADR-0058)

**What changes.**

- The web application reports its own render errors, uncaught errors and
  unhandled rejections to `POST /api/v2/telemetry/client` on the same
  deployment, scrubbed in the browser first (no address query, home folder,
  token or conversation text; the route template, never the URL).
- It follows the **Web Application** policy of **Admin › Configuration ›
  Client Telemetry**, whose default is `default_on` at `errors`: browsers
  start reporting after the upgrade. At most one report per distinct error
  a minute, 5 a minute and 20 per page load; a `403` stops it until reload.
- The desktop app's build of the same pages follows the **Desktop App**
  policy (default `default_off`), never the web one.
- No migration, no new setting.

**Who is affected.** Every install with browser users.

**What to do.**

- To keep browsers from reporting, set **Web Application** to `default_off`
  or `forbidden` before or after the upgrade.
- Expect `client_telemetry_reports_accepted_total` to start moving.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
