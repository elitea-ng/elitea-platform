---
date: 2026-12-23
---

## An evaluation run checks that the version belongs to the agent

Starting an evaluation run now fails with a clear reason if the agent is not in the project, or if the version is not a version of that agent. No run is created. Before, a run could pair one agent with another agent's version, and its results then described neither. A release gate with such a pair fails with the same reason. See [Agents](/menus/agents).
