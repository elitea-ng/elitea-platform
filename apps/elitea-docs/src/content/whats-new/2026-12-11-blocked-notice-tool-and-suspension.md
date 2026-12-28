---
date: 2026-12-11
---
## Blocked notice for refused tool calls and for runs a suspension stops

**A refused tool call says what stopped it.** When a policy refuses a tool call, when you reject a call in the approval card, or when the run's egress policy refuses the host a call asked for, the call's row in the chat now ends as an error that carries the blocked notice of kind `tool_denied`, `approval_rejected` or `egress_refused`. The row keeps the tool name it always showed. The notice never names the tool, the host or the reason. It says that the event was reported when your organisation shows a sign-in security notice.

**A run that a suspension stops says so.** When an administrator suspends an agent, its project, a toolkit type or the platform while your chat run is in progress, the run now ends with "An administrator stopped this run." and the blocked notice of kind `suspended` instead of a quiet stop. The notice does not say which suspension applies or why. See [Runtime safety: What a person sees](/console/enterprise-controls/runtime-safety#what-a-person-sees-when-a-control-stops-their-work).
