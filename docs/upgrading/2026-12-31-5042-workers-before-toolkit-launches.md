# Workers start toolkits for a chat (#5042)

- **What changed.**
  - With the release guard of Auto-discovery (Console › Agents › Agent rules › Approvals › Auto-discovery) at **Governed, with toolkits**, a chat can start one toolkit for a task. The worker runs it as an agent of its own with the selected tools of this toolkit.
  - Auto-discovery offers of the toolkits of types `wikis_query`, `wiki_query` and `inventory_search` only the tools that read what is indexed. A toolkit of these types with none of them selected is not found.
- **Who is affected.** Only deployments that set the release guard to **Governed, with toolkits**. With **Legacy**, the default, chats work as before.
- **What to do.** Set the guard to **Governed, with toolkits** only after every replica of `elitea-main` and of the agent worker has this version. An older worker finds a toolkit for a chat and does not start it: the model reads that only agents and pipelines can be started, and the chat goes on.
