---
date: 2026-12-10
---
## Blocked notice for a suspended agent and for refused tool calls

**A suspended agent says so.** When an administrator has suspended an agent, its project or the platform, a chat message, continue or regenerate that the suspension refuses now carries the typed blocked notice of kind `suspended`. The notice says that a control stopped the work and, when your organisation shows a sign-in security notice, that the event was reported. It never says which suspension applies or why. See [Runtime safety: What a person sees](/console/enterprise-controls/runtime-safety#what-a-person-sees-when-a-control-stops-their-work).

**Tool-call notices are checked.** A tool call refused by policy, rejected in the approval card, or refused for its outbound host can carry a notice of kind `tool_denied`, `approval_rejected` or `egress_refused` at the row of the call. Elitea keeps only the kind, the support reference and whether the event was reported, and removes anything else, so a notice never names the tool, the host or what the control matched.
