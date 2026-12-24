---
date: 2026-12-23
---

## The GUID switch check is ready to use

`elitea-migrate switch -check` now ends with `0` when only the work of the confirmed run is left, and with `3` and a `blocking` list when you must act first. It also reads the secrets, the command streams and the budget counters, and says if the guard of the releases is off. `elitea-migrate -all-tenants` now works on a database that was converted to GUIDs, so the migrate hook can stay on at the first start. The file of old numbers has two new columns, `old_digest` and `new_digest`. See the [GUID switch runbook](/deployment/guid-switch-runbook).
