---
date: 2026-12-22
order: 4
---

## Monitoring now runs: on a schedule, on demand, and as a health check

Agents on **Settings > Monitoring** are now scored. An agent in Live mode, or a Hybrid agent that cannot read history, is run on a health check of its own: platform probes plus its conversation starters, as one model call with no tools. A pass means the instructions answer well; it does not show that the agent's tools or knowledge sources work. Platform administrators edit the probes under Administration > Configuration. A project admin can press **Run now** on a row, and the routine runs every due agent hourly.

Reading real chats still needs the platform switch and the project's agreement, withdrawing the agreement stops the next read and erases the kept text within the hour, and only a project admin can open the masked reading of a turn. See [Monitoring](/menus/settings/monitoring).
