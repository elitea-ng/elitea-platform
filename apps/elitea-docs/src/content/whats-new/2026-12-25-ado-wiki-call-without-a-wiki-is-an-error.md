---
date: 2026-12-25
---

## Azure DevOps wiki: a call without a wiki is an error

When an Azure DevOps wiki tool is called without a wiki and the toolkit has no default wiki, the agent now gets an error that says to pass **wiki_identified** or set the default wiki in the toolkit. Before, it got a normal answer that started with `Error`, which looked like a success in the run trace. See [ADO wiki toolkit](/integrations/toolkits/ado_wiki_toolkit).
