# Mobile: Send report with a preview and a local report slot (#2706, ADR-0058 E9.14)

**What changes.** The mobile app keeps the latest scrubbed error report in the
device's secure storage (`az.telemetry.report`, at most 16 KiB), at any
telemetry level, and offers **Send report** with a preview. A send posts that
text once to the existing `POST /api/v2/telemetry/client`, whatever the level,
and is refused as before under a `forbidden` policy.

**Who is affected.** People who use the mobile app. Nothing changes in the
database, the contract, the chart values or the server.

**What to do.** Nothing. To keep mobile error reports out, set the **Mobile App**
client telemetry policy to `forbidden`: the button is then hidden and nothing is
sent. A kept report is never sent without a person's act, and Log out & wipe
removes it.
