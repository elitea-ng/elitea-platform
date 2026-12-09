---
date: 2026-12-09
---
## Agent editor: working links, Discard, and Test run History

Several fixes on the agent page:

- **Create a credential** on a toolkit's credential banner opens the credential form inside the app, in a new tab. It opened a Not Found page before. The usage link on the budget warning banner is fixed the same way.
- The open icon on an attached toolkit or MCP opens that toolkit in a new tab, in the agent's project. It used to fall back to the toolkit list. A toolkit editor now opens any toolkit of the project, not only the first 100.
- The button next to **Save** on a saved agent or pipeline reads **Discard** and is enabled only once you have unsaved changes. The create pages keep **Cancel**.
- Deleting an agent or a pipeline from its page removes it from the list at once, without a reload.
- The agent **History** tab lists the runs of the agent's Test chat, as the pipeline History does. Other chats that used the agent are not listed.
- Opening an agent no longer logs a 404 in the browser console for an agent that did not come from the Marketplace.

See [Agents](/menus/agents#history).
