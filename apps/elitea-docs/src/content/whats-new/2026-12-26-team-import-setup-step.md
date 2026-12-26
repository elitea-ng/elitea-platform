---
date: 2026-12-26
---
## Team import: one setup step for delegation grants, credentials, tiers and models

Importing a team now has one setup step before anything is created. It lists each delegation grant of the team with its tools, read and write marked apart, and has a box to approve them. The box is off for a person who may not edit the agents. It starts empty and a file never ticks it: the approval is recorded under your name. Under the governed credential profile it reads **Request approval**, and a different person decides. In the same step you choose a credential for each toolkit, a risk tier for each agent with the tool-call cap of that tier, a model, and the always-draft setting of a GitHub toolkit. A toolkit with no credential is marked. A team file can suggest a tier, a model capability and a credential type in a `setup` block of `team.yaml`, and a file without one imports as before. A script reads the setup with `planTeamImportSetup` and sends its choices in the `setup` of `importTeam`. See [The setup step](/how-tos/agents-pipelines/import-export#the-setup-step) and [Factory agents](/how-tos/agents-pipelines/factory-agents).
