---
date: 2026-12-10
---
## Own database roles for the LLM gateway and the worker

The LLM gateway and the agent worker can now each connect with a PostgreSQL role of their own. The gateway's role reads and writes only its budget, usage and request-log tables and the provider rows it needs. It has no access to the project secret vault or to user tables. The worker's role can open only the agent-state database, so the process that runs tenant toolkits cannot reach platform data. Set `postgresql.gatewayExistingSecret` and `agentStateMigrations.ownerDatabaseSecret` in the chart to turn them on. See [Deploy from scratch: The gateway's role and the worker's role](/deployment/from-scratch#the-gateways-role-and-the-workers-role).
