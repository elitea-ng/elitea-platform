---
date: 2026-12-21
order: 2
---

## Skills with a secret in their instructions can no longer be published

A value that looks like a secret or an API key in a skill's instructions now blocks publishing, as it does for an agent, and the server refuses the publish call as well as the dialog. In Agent Evaluation, a case that the input guardrail stopped now says **stopped by the input guardrail; the agent was not run** and is counted as a blocked guardrail event when the gateway's verdict was already written as the case settled. See [Publishing](/how-tos/agents-pipelines/publishing) and [Agents](/menus/agents).
