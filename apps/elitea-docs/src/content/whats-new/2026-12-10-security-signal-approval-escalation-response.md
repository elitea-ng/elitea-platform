---
date: 2026-12-10
---
## Detection rules can require approvals for a person's runs

**An approval escalation for the person a rule names.** A detection rule override can now bind the response `require_approval`. While it is active, each run that person starts needs an approval for every `write`, `delete`, `external_send`, `payment` and `code_execution` tool call, as well as the categories of the agent's risk tier, even when the Approval Policy section was never saved. A run that is already in progress keeps its policy. The escalation ends at its expiry (one hour by default, at most one day), or earlier when you end it. See [Responses](/console/enterprise-controls/security-signals#responses).
