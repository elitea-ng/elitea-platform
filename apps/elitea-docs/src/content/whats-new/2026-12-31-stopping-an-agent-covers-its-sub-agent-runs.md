---
date: 2026-12-31
---
## Stopping an agent also covers its runs as a sub-agent

"Stop agent", the circuit breaker, a dismissal and a lapsed certification now cover an agent wherever it runs, also when another agent or an Orchestrator starts it as a sub-agent. A suspended agent is not started as a sub-agent. The agent that holds it goes on without it and says which agent was left out, and the model of an Orchestrator chat reads "This agent is suspended." A run that already holds the agent as a sub-agent is stopped with the suspension. The Orchestrator no longer lists a suspended agent. See [Runtime safety](/console/enterprise-controls/runtime-safety/#an-agent-as-a-sub-agent).
