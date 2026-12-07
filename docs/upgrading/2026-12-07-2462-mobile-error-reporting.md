# Mobile app: error reports to the workspace (#2462, ADR-0058)

**What changes.**

- The mobile app can now report its own errors to the workspace it is signed
  in to, at `POST /api/v2/telemetry/client`: a screen that fails to draw, an
  uncaught error and an unhandled promise rejection. It sends to nobody else.
- The app follows the **Mobile App** policy in **Admin › Configuration ›
  Client Telemetry**, from its sign-in and refresh responses. The default is
  `default_off`, so with the defaults the app builds and sends nothing.
- The person's Settings control and the managed configuration (MDM) key come
  in a later release (#2464). Until then a mobile app reports only when the
  **Mobile App** policy is `default_on` or `required`.
- On the device: every report goes through the shared scrubber; at most one
  report per error per minute, 5 a minute and 20 while the app runs; a report
  that fails to send is dropped, not retried. A `forbidden` policy, or the
  server's `telemetry_forbidden`, stops the app reporting for that session; a
  policy change applies from the next session. An error that ends the app
  waits up to two seconds for its report.
- A screen that fails to draw now shows **Something went wrong** with **Try
  again** instead of a blank app, whatever the policy.
- No migration, no new setting, no contract change.

**Who is affected.** Installs whose **Mobile App** policy is `default_on` or
`required`, once people update the app. With the default (`default_off`)
nothing changes.

**What to do.**

- Nothing is required.
- To keep the mobile app from reporting, leave the **Mobile App** policy at
  `default_off` or set it to `forbidden`.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
