---
date: 2026-12-23
---

## Clearer page names and search by plain words in the admin console

Some admin pages have new names that say what they hold. **LLM Governance** is now **Model limits and rules**, **Agent policies** is **Agent rules**, the agent **Credentials** page is **Agent credentials**, and **Access requests** is **App and project requests**, so it no longer shares a name with emergency access. The addresses do not change. The names are translated in every language.

Approving a request for a new project now asks you to confirm, and says that a project will be created with the person who asked as its administrator.

Admin search finds a page by plain words too: "invite" finds **Users**, "SSO" finds **Identity providers**, "stop" finds **Kill switch**. Every word must match, in any order. With nothing typed, search lists every page you can open, and it says how many more pages need another role. On the **SCIM** page, a role that cannot read the client credentials now sees only the group bindings, view only. See [Admin overview](/console/overview#search-the-console-cmdctrlk).
