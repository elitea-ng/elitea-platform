---
date: 2026-12-23
---

## Chat templates for new chats

A project can now keep up to five chat templates in Settings > General: a name and a set of agents, pipelines, toolkits, MCPs and skills, one of which can be the default. **New chat** starts with the default template's participants, added with each person's own permissions; anything a person may not use is left out and named. The project administrator edits the templates. Where a deployment keeps models at the platform level, **Add model** in a project is dimmed with the reason.

## The pipeline editor says why a run would be refused

When a saved pipeline holds something a run refuses, such as an `input` or `output` that is not declared in `state`, the flow editor now shows the reason in an alert above the canvas, with a **Show node** button when it names a node, and **Test Pipeline** says why it cannot start. Before, you learned it only when a run ended with a general error. Saving a draft is never blocked.
