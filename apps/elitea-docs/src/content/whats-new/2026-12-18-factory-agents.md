---
date: 2026-12-18
---
## Factory blueprints: agents that triage, review and open draft pull requests on GitHub

Four new blueprints work on a GitHub repository from a web conversation. **Factory Triage** reads an issue and writes a triage report, and **Factory Reviewer** gives a pull request one review pass with its CI result. Both read only. **Factory Docs Writer** writes the docs of a change on a branch. The **Factory team** adds **Factory Lead**, which calls the other three as nested agents and opens draft pull requests; a person merges them. Each agent names its GitHub tools one by one, carries run caps, and treats issue text from people outside the repository as data. They share a new repository-rules skill that you can also import alone under **Skills**. See [Factory agents](/how-tos/agents-pipelines/factory-agents) for the setup and the run caps to use, and [Wake an agent when CI finishes](/how-tos/credentials-toolkits/webhooks-and-triggers#wake-an-agent-when-ci-finishes) for a GitHub webhook that starts an agent.
