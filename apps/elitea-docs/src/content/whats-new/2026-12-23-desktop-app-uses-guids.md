---
date: 2026-12-23
---

## The desktop app uses GUIDs and clears its local history once

The desktop app now speaks client contract 2.0. Projects, agents, versions, toolkits, skills and chats are named by a GUID in every request, in the app's own commands and in the files it keeps. An old number is never sent.

The first start of this version clears the local thread history and the agent sessions of the older version, and each folder forgets its project, so bind the project again. Your threads are on the server, and the next message in a thread seeds its session again. Folders, settings, sign-in, local agents, rules and hooks stay as they were.

An editor that starts the app as an agent (`--acp`) must now give `ELITEA_PROJECT_ID`, `ELITEA_AGENT_ID` and `ELITEA_AGENT_VERSION_ID` as GUIDs. A number is refused with the name of the variable.
