# Client telemetry: the receiving route and the server scrubber (#2697, ADR-0058)

**What changes.**

- A new route, `POST /api/v2/telemetry/client`, receives error reports from
  the web application, the desktop app and the mobile app (client contract
  1.83). It accepts a browser session or an app session only, and refuses a
  personal access token and every kind whose **Client Telemetry** policy is
  `forbidden`. A report's `level` above the policy's level is refused too.
- The server scrubs every free-text field again with the client's rules,
  then drops a field that still holds a credential of the platform secret
  rules. It drops and counts a field over its bound, a route that is not a
  route template and a breadcrumb outside the allowlist, and keeps the
  report.
- Limits: 16 KiB per report, 30 reports a minute per person and 120 per
  client address on each replica (429 with `Retry-After`). The per-address
  limit uses the trusted proxy ranges already set for SCIM and native
  sign-in.
- Four new counters on Main's metrics listener:
  `client_telemetry_reports_accepted_total`,
  `client_telemetry_reports_refused_total{reason}`,
  `client_telemetry_fields_scrubbed_total` and
  `client_telemetry_fields_dropped_total{reason}`.
- No app sends a report yet, and an accepted report is counted and
  discarded: forwarding to the collector comes in a later release. No
  migration.

**Who is affected.** Every install. Nothing reaches the route until the app
reporters ship.

**What to do.**

- Nothing is required. To keep every app from reporting, set all three
  policies to `forbidden` in **Admin › Configuration › Client Telemetry**.
- If you alert on new metric names, add the four counters.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
