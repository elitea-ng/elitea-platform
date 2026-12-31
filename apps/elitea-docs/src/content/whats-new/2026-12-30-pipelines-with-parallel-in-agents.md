---
date: 2026-12-30
---
## Agents and orchestrators can run pipelines with Parallel and Map

An agent or an orchestrator can now run a saved pipeline that has a Parallel or Map node. If a branch asks a person for input, the run pauses and continues from the same place when the answer arrives, and the spawn budget of the run is not counted twice. The nesting limit of 6 tiers applies across agents and pipelines. Update the platform service before the agent runner, as the upgrade note says.
