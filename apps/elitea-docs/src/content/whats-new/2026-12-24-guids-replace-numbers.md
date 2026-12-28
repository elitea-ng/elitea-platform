---
date: 2026-12-24
order: 10
---

## Projects, chats, agents and toolkits have GUIDs, not numbers

Projects, chats, agents, pipelines, versions, toolkits, skills and agent teams now have a GUID instead of a number. You see it in links, in the API, in the command line and in the apps. Your chats, agents, pipelines, schedules, webhooks and their history stay. Every wiki and knowledge graph stays too.

What you notice after the upgrade:

- A link or bookmark that holds an old number opens the "Page not found" page. Open the object from the app and save the new link.
- A run that was open during the upgrade is ended. The chat says "Run ended by an upgrade". Send your message again to start it again.
- You stay signed in on the web. A project that a browser saved with an old number is dropped, so choose it again.
- The desktop app 2.0.0 clears its local thread history once at the first start. Your threads are on the server. Bind each folder to its project again.
- The mobile app 2.0.0 loads its chats and notifications again at the first start. Waiting text and drafts are dropped.
- In the command line and the Pi extension, `--project` takes the GUID that the web app shows.
- An app older than 2.0.0 asks you to update.

Webhooks keep their address. Old pipeline trigger addresses stop working and answer `401`.

Administrators: the upgrade is one automatic step and the platform is down for a while. Read [What the GUID upgrade does and how to read its log](/deployment/guid-upgrade/) before you start. API users: see [Object ids and client contract 2.0](/reference/object-ids/).
