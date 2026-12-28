---
date: 2026-12-12
---
## A refused credential pauses an export sink, and dead letters can be sent again

**A refused credential no longer looks like bad content.** When a SIEM receiver answers 401 or 403, or a token request is refused, the export sink pauses. Its events wait, nothing is dead-lettered, and one `platform.export_degraded` signal says which sink is paused. Two sinks that pause together give two signals. The other sinks continue. When you rotate the credential, the sink resumes by itself and delivers every waiting event. The sink read shows `health`, `paused_since` and the last error class. The wait between offers of a failing sink is capped at 5 minutes; set the cap per sink with the option `max_backoff`. See [A refused credential pauses the sink](/console/audit-trail#a-refused-credential-pauses-the-sink).

**Re-drive dead letters.** An administrator with `security.export.manage` can send the dead letters of a sink again, all of them or a time range. Each event is sent once, with its `event_id`, through the sink's identity mode, and keeps the pseudonyms of its first send. The request is audited. The answer says how many dead letters wait for a stream that this export does not relay. See [Re-drive dead letters](/console/audit-trail#re-drive-dead-letters).
