# Mobile app: error-reports control in Settings and the managed key `telemetry_level` (#2464, ADR-0058 E9.7)

**What changes.**

- The mobile app has **Settings › Error reports**: Off, Errors and, when the
  workspace's Mobile App client telemetry level allows it, Errors and
  performance. The choice is kept per workspace and wiped with it.
- A new managed configuration key, `telemetry_level` (string: `off`, `errors`
  or `errors_and_performance`), on iOS AppConfig and Android managed
  configuration. It sets the level and shows the control read only as
  "Managed by your organization". It never turns reports on under a
  `forbidden` policy, and a `required` policy's level still wins. Any other
  value is ignored and reported in the MDM feedback under `ignored_keys`.
- After the first sign-in to a workspace the app shows a first-run notice
  about error reports once. Until it is acknowledged, the app sends no report
  for that workspace, whatever the policy.

**Who is affected.** Deployments whose Mobile App client telemetry policy is
`default_off`, `default_on` or `required`, and organizations that manage the
mobile app with an MDM. Nothing changes on the server, in the contract or in
the database.

**What to do.**

- To set the level on managed devices, add `telemetry_level` to the app's
  configuration policy. Android EMM consoles list it after the app update
  publishes its new restrictions.
- With `default_on` or `required`, expect reports from a device only after its
  person has acknowledged the first-run notice once.
