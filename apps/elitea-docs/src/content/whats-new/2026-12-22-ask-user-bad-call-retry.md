---
date: 2026-12-22
---

## A clarifying question that the model words wrongly no longer stops the chat

When an agent's call to ask you a question was malformed, the whole turn ended with "The runtime operation failed." Now the agent is told what was wrong and asks again, or goes on without asking. The agent's step limit still applies, so a model that keeps sending bad questions ends the turn at that limit.
