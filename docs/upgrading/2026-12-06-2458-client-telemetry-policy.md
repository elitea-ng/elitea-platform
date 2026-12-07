# Configuration: client telemetry policy per client kind (#2458, ADR-0058)

**What changes.**

- A new Configuration section, **Client Telemetry** (`client_telemetry`,
  read with `platform.config.view`, saved with `platform.config.manage`),
  holds one policy per client kind (`forbidden`, `default_off`, `default_on`,
  `required`) and one level (`errors`, `errors_and_performance`). Nothing is
  stored until an administrator saves it; until then the defaults apply: web
  `default_on`, desktop `default_off`, mobile `default_off`, level `errors`.
  No migration: the values live in the existing platform configuration table.
- Client contract 1.79: the native token response carries the entry of the
  device's own kind (`client_policy.client_telemetry`), the platform settings
  response the caller's kind's entry, and the anonymous discovery document
  the desktop and mobile entries only (two values each). The discovery
  document's cache headers are unchanged, so a saved change reaches a client
  that has not signed in within the existing cache lifetime.
- No app sends a report yet: the receiving route and the reporters come in
  later releases.

**Who is affected.** Every install. With the defaults, the web application
will be allowed to report errors to this deployment once its reporter ships;
the desktop and mobile apps stay off until the person turns reporting on.

**What to do.**

- To keep every app from reporting, set all three policies to `forbidden`
  before the reporters ship.
- To make reporting mandatory on one kind, set its policy to `required`.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
