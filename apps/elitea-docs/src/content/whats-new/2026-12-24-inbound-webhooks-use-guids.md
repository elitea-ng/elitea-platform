---
date: 2026-12-24
---

## Inbound webhooks go through the upgrade to GUIDs

A webhook made with the webhook resource keeps its address (`/api/v2/hooks/<GUID>`) and its secret through the upgrade. Its agent, version and tools are named by GUID in the API and in the Webhooks section of the web app. A webhook whose agent or version is gone at the upgrade is removed with them, and so is its entry in the address directory. The notice of a suspended webhook names the version by its GUID.
