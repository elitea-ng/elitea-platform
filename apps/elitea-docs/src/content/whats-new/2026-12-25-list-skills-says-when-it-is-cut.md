---
date: 2026-12-25
order: 20
---

## The model is told when its skill list is cut, and can search all your skills

When a project has more skills than one list holds, the list the model gets now says it is partial: how many skills it holds, how many match, and that more exist. A search from the model now reaches every skill the person can read, not only the first 64 the chat loads. A skill found this way is marked as not loaded in the turn: pick it with `~name` or pin it to the conversation to use it. An agent with "Use project skills" off still knows only its own skills.
