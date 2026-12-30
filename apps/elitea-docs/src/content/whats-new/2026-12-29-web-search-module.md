---
date: 2026-12-29
---
## A Web search switch for chats and agents

Chats and agents have a new module, **Web search**, in **Modules**, in an agent's **Tools** section and in **Settings › General › Default Modules**. It gives the assistant `web_search` and `web_fetch` without creating a toolkit. It is off for everyone: each search costs money and sends its query to an outside company. The switch is available when a search provider is connected, and shows "No search provider is connected" when none is. A Web search toolkit that is already attached is used instead of the switch. A person who had stored a Web search default in their profile keeps it: it takes effect for new chats and agents as soon as a provider is connected. The API contract is now 2.3 (the new name `web_search` in the lists of internal tools and in the runtime capabilities), and its text on a conversation that holds both a toolkit and an agent now says what the platform does: the agent's turns get the toolkit.
