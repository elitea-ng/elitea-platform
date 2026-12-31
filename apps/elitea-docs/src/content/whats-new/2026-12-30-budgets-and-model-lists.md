---
date: 2026-12-30
---
## Budgets, model lists and provider refusals are clearer

A budget rule can only be written with the monthly period; rules stored earlier with another period are still enforced as monthly. A platform default budget applies to projects only, not to single members: add a member budget to cap members. When the number of gateway replicas is too large for a project budget, the chart refuses to render instead of starting a replica that refuses every call. A call reads the budget less often, and a change of a model row or a credential row reaches every gateway replica at once. The gateway warns when two models of one project have the same name, and counts them. A refusal by the model provider is marked as the provider's, and a run brief that was refused by a budget stops at once instead of asking three times. Operators: see the upgrade notes of 30 December 2026.
