---
date: 2026-12-23
---

## Mobile app, command line and Pi extension use GUIDs

Projects, agents, chats and the other objects are now named by a GUID, as in the web app. The mobile app starts with the store of the previous version and drops the saved copy of chats and notifications and the selected project at the first start, then loads them again. Text that was waiting to be sent and drafts of a project that had only a number cannot be tied to a GUID safely, so they are dropped. A saved link with an old number opens the "not found" page.

In the `elitea` command line and the Pi extension, `--project`, `.elitea/project.json` and the agent of `elitea ask` take the GUID shown on the project or the agent in the web app. A project named by an old number is refused with a message that says how to choose it again, and no other project is used in its place.
