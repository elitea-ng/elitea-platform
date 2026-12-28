---
date: 2026-12-07
---
## The circuit breaker can stop an agent that guardrails keep blocking

The agent circuit breaker has a fifth rule, **Blocked by Guardrails (%)**. Set it per risk tier in **Configuration › Circuit Breaker**, and the breaker stops an agent when more than that share of its latest runs had a request blocked by a guardrail. It is off by default. An administrator must resume an agent this rule stops. See [Runtime safety](/console/enterprise-controls/runtime-safety#what-is-enforced).
