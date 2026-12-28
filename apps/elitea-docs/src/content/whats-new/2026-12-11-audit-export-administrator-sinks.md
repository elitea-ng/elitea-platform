---
date: 2026-12-11
---
## Administrators can add SIEM sinks

**Administrators can add export sinks through the API.** A holder of `security.export.manage` can now list, create, change and delete SIEM export sinks, request a backfill, and send a test event to a sink. The test sends one `platform.sink_test` event through the sink and shows the receiver's status code. Secrets are write-only: no answer returns them. The operator controls which targets are allowed and can turn administrator sinks off. See [The API of administrator sinks](/console/audit-trail#the-api-of-administrator-sinks).
