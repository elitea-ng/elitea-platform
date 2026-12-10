# Desktop app: the managed key `telemetry_level` on Macs (#2705, ADR-0058 E9.13)

**What changes.**

- A configuration profile can set the desktop app's client telemetry level
  on a Mac: the string key `telemetry_level` (`off`, `errors` or
  `errors_and_performance`) in a Custom Settings
  (`com.apple.ManagedClient.preferences`) payload for the app's bundle
  identifier, next to `support_contact` and `local_work_full_auto`.
- Only a value the profile enforces counts. A value written with
  `defaults write`, or any value other than the three levels, is ignored.
- The managed level beats the person's choice and the policy's default,
  capped at the policy's level. The Desktop App client telemetry policy still
  wins: `forbidden` keeps the app silent, and `required` keeps the policy's
  level.
- **Settings › Privacy** shows the managed level read only with "Managed by
  your organization". The app stores the key nowhere and reads it again
  whenever its window comes back to the front, so a profile change applies
  without a relaunch.
- The host state the app's webview reads gains `managedTelemetryLevel`.

**Who is affected.** Organizations that manage Macs with an MDM. Windows and
Linux read no managed key yet. Nothing changes on the server, in the contract
or in the database.

**What to do.**

- To set the level on managed Macs, add `telemetry_level` to the app's
  Custom Settings payload and push the profile.
- Nothing to do otherwise.
