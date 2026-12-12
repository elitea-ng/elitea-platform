---
date: 2026-12-12
---
## Export keeps the agents and pipelines an agent uses

**An agent exports with what it uses under Tools.** An agent that uses other agents or pipelines now downloads as an `.agent.zip`. The zip holds the agent's file and one file for each agent and pipeline it uses, at the version it uses. The agent's file names them under `nested_agents` and `nested_pipelines`. Before, the download held the agent alone, and the imported copy had nothing attached.

**Import attaches them again.** The import summary lists every agent and pipeline of the zip. The import creates them all, and the copy of the agent has its pipeline under **Tools**. An attached agent or pipeline that the file does not carry is named in the summary, and the agent imports without it. See [Import and export entities](/how-tos/agents-pipelines/import-export).
