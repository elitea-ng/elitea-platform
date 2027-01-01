---
date: 2026-12-31
---
## Questions of Auto-discovery check your permission and your own sign-in

When the release guard of Auto-discovery is past Legacy, a tool inside an agent or a pipeline that Auto-discovery starts is checked at each call. A call that does more than read needs the permission to run tools at that moment. The first call of a toolkit that uses your personal credential asks you once in each chat, also when the tool only reads. Through the API, a decision can also allow or refuse a `write` tool for the rest of the chat, and you can list and remove those answers; the chat does not show this choice yet. Nothing changes while the guard is at Legacy, which is the default. See [Agents and pipelines that Auto-discovery starts](/console/enterprise-controls/runtime-safety#agents-and-pipelines-that-auto-discovery-starts).
