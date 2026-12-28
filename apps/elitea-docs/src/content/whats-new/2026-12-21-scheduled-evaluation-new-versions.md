---
date: 2026-12-21
---
## Scheduled evaluation scores agents that are not published

- **New and changed versions get a score.** When a release gate suite has **Re-evaluate every (days)** set, the platform now also scores the agent's default version. You do not have to publish the agent first.
- **A fresh score is kept.** The platform scores a version again only when it changes, or when the score of a suite is older than the period of that suite.
- **The spend is limited.** An agent is scored at most once a day, and only after its version stays the same for 15 minutes. The project's budget applies.
- **The score is information only.** It does not change a release gate or a certification, and it blocks nothing.

See [Scheduled evaluation](/console/schedules-and-tasks#scheduled-evaluation).
