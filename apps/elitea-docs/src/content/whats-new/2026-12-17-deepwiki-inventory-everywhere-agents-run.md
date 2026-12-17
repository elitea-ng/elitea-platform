---
date: 2026-12-17
---
## DeepWiki and Inventory in sub-agents and the desktop app, and agents can read the code

DeepWiki and Inventory toolkits now work wherever an agent runs: in sub-agents and saved pipelines another agent calls, and in the desktop app's local agent, as you, in the conversation's project. An **inventory_search** toolkit can read the code itself with **read_file**, **search_code** and **get_entity_content**, with the same sources, credentials and limits as Inventory's Ask panel, keeping nothing afterwards. A **wikis_query** toolkit can search the wiki's code with **search_code**. And **wiki_query**, which picks the right wiki among the project's wikis by the question, is available to agents again, without its delete tool. A run under the enterprise credential profile can use their search and read tools on generated wikis and graphs, and nothing that reads the repository or calls a model. See [Using DeepWiki and Inventory from agents and chats](/menus/deepwiki-and-inventory#using-deepwiki-and-inventory-from-agents-chats-and-pipelines).
