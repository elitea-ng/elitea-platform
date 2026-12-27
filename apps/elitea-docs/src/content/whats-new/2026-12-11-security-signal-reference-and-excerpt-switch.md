---
date: 2026-12-11
---
## Security signals can point to their step content

**A sink can carry a reference token.** Set a sink's `contentLevel` to `reference` and raise `content_level_ceiling` to `reference`. Each signal on that sink then carries a signed token in `signal.evidence.ref` that points to the step content where the finding was made. The token holds no content, opens nothing by itself and expires after 7 days. When there is no content to point to, the signal has a `content_unavailable:` label instead. See [Content levels](/console/enterprise-controls/audit-evidence-and-retention#content-levels).

**Projects have an excerpt switch.** A project administrator can turn on security signal excerpts in **Settings**, **General**. The switch is off by default. Each change is in the security audit, and turning it on raises `platform.sink_changed`. The excerpt itself comes in a later release. See [Two parties, or one person twice](/console/enterprise-controls/data-protection#two-parties-or-one-person-twice).
