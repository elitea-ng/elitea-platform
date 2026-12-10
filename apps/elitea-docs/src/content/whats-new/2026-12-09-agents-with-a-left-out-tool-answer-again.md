---
date: 2026-12-09
---
## Agents with a tool the chat leaves out answer again on OpenAI models

An agent whose toolkit selects a tool the chat does not offer, such as **Index data** on an Artifact toolkit, failed every chat with "Request refused by policy" on OpenAI-family models. The worker told the model which tools it left out in a form those providers refuse. It now says so in the agent's instructions, so the chat answers, and later turns of the same chat answer too. The chat still shows the "Some tools were not available in this reply" notice.
