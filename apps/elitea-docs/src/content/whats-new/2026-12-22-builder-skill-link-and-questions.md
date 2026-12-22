---
date: 2026-12-22
order: 2
---

## Agent & Pipeline Builder: a new skill has a link, and a vague request gets a question

**Skill link.** When the builder creates a skill in chat, the reply now names it as a link that opens the skill editor, as it already did for agents and pipelines. The chip under the reply shows it too.

**Questions first.** With **Agent & Pipeline Builder** on, the chat model is told to ask what the entity is for when the request leaves it open ("Create a skill for onboarding."), instead of inventing it. It asks with **Ask User** when it has it. See [Agent & Pipeline Builder](/how-tos/chat-conversations/elitea-mcp-tools).

**Honest errors.** When a builder action fails on the platform, the chat says the action failed and that its result is unknown, and the model is told to check whether the change took effect before it tries again, so it does not make a second skill. It says the service is unavailable only when the service could not be reached.
