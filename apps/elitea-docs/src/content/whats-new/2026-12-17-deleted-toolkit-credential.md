---
date: 2026-12-17
---
## Chat keeps answering when a toolkit's credential is deleted

When a toolkit in a chat (or an agent's own toolkit) uses a credential that was deleted, the reply now comes from the other tools, and the **Some tools were not available in this reply** notice names the toolkit that was left out. Before, every turn of the chat was refused with "This agent turn requires the current execution path". In the **Participants** panel the toolkit's row now shows "Credential … is not found" and a **Check the toolkit** link that opens its settings. See [How to use credentials](/how-tos/credentials-toolkits/how-to-use-credentials).

Also in this release: when **Regenerate** is refused, the earlier answer stays and the reason is shown under it, instead of nothing happening.
