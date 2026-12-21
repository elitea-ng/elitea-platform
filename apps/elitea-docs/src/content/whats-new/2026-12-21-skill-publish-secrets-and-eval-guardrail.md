---
date: 2026-12-21
order: 2
---

## Skills with a secret in their instructions can no longer be published

A value that looks like a secret or an API key in a skill's name, description or instructions now blocks publishing, as it does for an agent, and the server refuses the publish call as well as the dialog. In Agent Evaluation, a case a guardrail stopped now says so and is counted as a blocked guardrail event, when the gateway's verdict is already recorded as the case settles; a block that settles first still reads as a rejected model request until a follow-up lands. See [Publishing](/how-tos/agents-pipelines/publishing) and [Agents](/menus/agents).
