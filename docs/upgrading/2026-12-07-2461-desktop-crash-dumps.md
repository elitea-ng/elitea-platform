# Desktop crash dumps and the client telemetry level (#2461, ADR-0058)

**What changes.**

- A crash of the desktop app's host writes a local crash dump into
  `crash-dumps/` under the app's data folder: scrubbed, at most 64 KiB,
  mode `0600`, the newest five kept.
- The dumps leave the device only when the level allows: the **Desktop App**
  policy (`desktop_policy`, default `default_off`) with the person's choice,
  never above the policy's level. At `errors`, the next start sends each
  unsent dump once to `POST /api/v2/telemetry/client` and marks it sent.
- A new managed key on macOS, `telemetry_level` (`off`, `errors`,
  `errors_and_performance`) in a Custom Settings payload: it beats the
  person's choice and locks it; `forbidden` and `required` still win.
- Three new host commands for the app's own pages: `telemetry_level`,
  `telemetry_set_level` and `telemetry_webview_error` (keeps the latest
  webview error; sends nothing).
- No migration.

**Who is affected.** Desktop app users. At the default nothing is sent.

**What to do.**

- Nothing is required. To keep desktops from ever sending a dump, set
  **Desktop App** to `forbidden`.
- Endpoint backup or cleanup rules: the new folder holds at most five small
  files.
- Details: `apps/elitea-desktop/README.md` ("Crash reports") and
  `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
