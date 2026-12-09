# The content security policies name their report endpoint (#2701, ADR-0058)

**What changes.**

- The content security policies the platform serves to its pages now
  end with `report-uri /api/v2/telemetry/csp; report-to csp`, and their
  responses carry `Reporting-Endpoints: csp="/api/v2/telemetry/csp"`:
  - the web application's pages (nginx, `apps/elitea-web/nginx/security-headers.conf`);
  - the admin console (Main);
  - the sign-in pages (Main: the SSO, form, chooser, re-authentication,
    native app and sealed sign-in pages, and the default policy of the
    sign-in routes' other answers);
  - the Microsoft sign-in window (Main).
  Downloads served with `sandbox` and the API reference page keep their own
  policies without it.
- Browsers now post a report of each blocked load to the route added in
  #2466 (`POST /api/v2/telemetry/csp`), which turns it into a
  `device.csp_violation` security signal. The address is relative, so it
  resolves to the deployment's own origin.
- No other directive, source or hash changed, and the endpoint is on the
  enforcing policy (no report-only copy). The desktop app's webview policy
  is unchanged and names no endpoint: the desktop sends no report.
- No migration, no new setting.

**Who is affected.** Every install that serves the web application or the
admin console to browsers.

**What to do.**

- If a reverse proxy, CDN or ingress in front of the deployment rewrites or
  replaces the `Content-Security-Policy` header, keep the two report
  directives, and pass the `Reporting-Endpoints` header through.
- If an edge rule blocks unauthenticated `POST` requests under `/api/`,
  allow `POST /api/v2/telemetry/csp` (as for #2466); otherwise browsers'
  reports are refused at the edge and no signal is recorded.
- Expect `client_telemetry_csp_reports_accepted_total` to start counting.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
