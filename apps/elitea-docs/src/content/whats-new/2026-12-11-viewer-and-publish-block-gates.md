---
date: 2026-12-11
---
## Viewers get a read-only editor, and Publish follows Block Agent Publishing

**A Viewer no longer sees controls the server refuses.** A project Viewer opens an agent or a pipeline read-only, with no Save, Save As Version, Discard, Edit with AI or Delete. On an agent the Viewer keeps the version selector, the test chat, Export and the menu. On a pipeline they keep the version selector, Chat and the menu, without Test Pipeline. The agent menu offers Publish, Unpublish and Fork only to a role that holds them, and the Agents, Teams and Pipelines pages show Import only to a role that may import. Fork is offered to a role that may fork in the project the agent is in. See [Agents](/menus/agents#what-a-viewer-sees).

**Publish is disabled while publishing is blocked.** With **Block Agent Publishing** on and the project not on the allowed list, the agent menu shows Publish disabled with the reason, and the wizard does not open. Unpublish stays available. See [Agent publishing](/how-tos/agents-pipelines/publishing).
